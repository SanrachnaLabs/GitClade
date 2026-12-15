#!/usr/bin/env python3
"""Extreme agent-fleet benchmark: GitClade vs. plain-git layouts.

Simulates a fleet of scripted (LLM-free) agents, each owning a slice of the
projects, editing files and committing as fast as it can. The same
deterministic edit stream runs against four systems:

  clade      one GitClade store, one project per app (forked from a template)
  repos      one independent git repository per app
  worktrees  one git repository, one branch + worktree per app
  monorepo   one git repository, one folder per app, everything on main

While the fleet runs, a chaos injector SIGKILLs a random fraction of the
operations (the whole process group, mid-flight), and the agent must recover
using only that system's own tooling plus, for plain git, a stale-lock
janitor. Afterwards every reported commit is checked against the store,
a batch of restorations is performed and verified byte-for-byte, and
`git fsck --full --strict` is run on every repository.

Standard library only. Runs one system at a time and deletes its data
afterwards (unless --keep), so peak disk use is one system's footprint.

Usage:
  python3 benchmarks/extreme/fleet_bench.py --preset smoke
  python3 benchmarks/extreme/fleet_bench.py --preset extreme --systems clade,repos
"""

from __future__ import annotations

import argparse
import concurrent.futures as cf
import datetime as dt
import hashlib
import json
import os
import platform
import random
import re
import resource
import shutil
import signal
import statistics
import subprocess
import sys
import tempfile
import threading
import time
from dataclasses import dataclass, field

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))

PRESETS = {
    #           projects agents commits/agent restores/agent
    "smoke":   dict(projects=100,    agents=10,  commits=10,  restores=2),
    "medium":  dict(projects=1_000,  agents=100, commits=50,  restores=2),
    "extreme": dict(projects=10_000, agents=500, commits=100, restores=2),
}

TARGETS = {"lost_commits": 0, "corrupted_objects": 0, "failed_restorations": 0}

LEDGER = "bench-ledger.txt"
LOCK_RE = re.compile(r"'([^']+\.lock)'")
LOCK_ERR_RE = re.compile(
    r"\.lock'?: File exists|Unable to create '[^']+\.lock'|cannot lock ref|"
    r"unable to write new index|could not lock|Another git process", re.I)
NOTHING_RE = re.compile(r"nothing to commit|no changes added to commit|nothing added to commit")

WORDS = ("const let return import export from async await props state render "
         "button input value items index count total user order price filter map "
         "reduce theme color layout grid header footer modal fetch data error "
         "loading effect memo ref click submit change route page list card").split()


# ---------------------------------------------------------------- utilities

def now() -> float:
    return time.monotonic()


def log(msg: str) -> None:
    print(f"[{dt.datetime.now().strftime('%H:%M:%S')}] {msg}", file=sys.stderr, flush=True)


def pct(values, q):
    if not values:
        return None
    s = sorted(values)
    i = min(len(s) - 1, max(0, int(round(q / 100 * (len(s) - 1)))))
    return s[i]


def lat_summary(values):
    if not values:
        return {"n": 0}
    return {"n": len(values), "p50_ms": pct(values, 50) * 1000, "p95_ms": pct(values, 95) * 1000,
            "p99_ms": pct(values, 99) * 1000, "max_ms": max(values) * 1000,
            "mean_ms": statistics.fmean(values) * 1000}


def children_cpu() -> float:
    r = resource.getrusage(resource.RUSAGE_CHILDREN)
    return r.ru_utime + r.ru_stime


def self_cpu() -> float:
    r = resource.getrusage(resource.RUSAGE_SELF)
    return r.ru_utime + r.ru_stime


def disk_usage(root: str, git_names=(".git", ".store")) -> dict:
    """Bytes on disk, split into version-control storage and workspaces."""
    out = {"git_bytes": 0, "git_files": 0, "workspace_bytes": 0, "workspace_files": 0}
    stack = [(root, False)]
    while stack:
        d, in_git = stack.pop()
        try:
            it = os.scandir(d)
        except OSError:
            continue
        with it:
            for e in it:
                g = in_git or e.name in git_names
                try:
                    if e.is_dir(follow_symlinks=False):
                        stack.append((e.path, g))
                        continue
                    st = e.stat(follow_symlinks=False)
                except OSError:
                    continue
                key = "git" if g else "workspace"
                out[key + "_bytes"] += st.st_blocks * 512
                out[key + "_files"] += 1
    return out


def blob_sha(data: bytes) -> str:
    return hashlib.sha1(b"blob %d\0" % len(data) + data).hexdigest()


def hash_workspace(ws: str) -> dict:
    """path -> blob sha for every file in a workspace, skipping .git."""
    res = {}
    for dirpath, dirnames, filenames in os.walk(ws):
        dirnames[:] = sorted(d for d in dirnames if d != ".git")
        for f in filenames:
            if f == ".git":
                continue
            p = os.path.join(dirpath, f)
            with open(p, "rb") as fh:
                res[os.path.relpath(p, ws).replace(os.sep, "/")] = blob_sha(fh.read())
    return res


# ---------------------------------------------------------- process running

@dataclass
class Run:
    rc: int = 0
    out: str = ""
    err: str = ""
    killed: bool = False
    timed_out: bool = False


class Stats:
    """Counters shared by every agent thread of one system."""

    def __init__(self):
        self.lock = threading.Lock()
        self.c = {}
        self.errors = {}

    def inc(self, key, n=1):
        with self.lock:
            self.c[key] = self.c.get(key, 0) + n

    def error(self, text):
        line = " ".join(text.strip().split()) or "(no stderr)"
        # group messages that differ only by project, hash or path
        line = re.sub(r"\bp\d{5}\b", "p#####", line)
        line = re.sub(r"\b[0-9a-f]{40}\b", "<sha>", line)
        line = re.sub(r"'/[^']*/(\.git|\.store)/", r"'…/\1/", line)[:300]
        with self.lock:
            self.errors[line] = self.errors.get(line, 0) + 1


class Runner:
    def __init__(self, env, stats: Stats, op_timeout: float):
        self.env = env
        self.stats = stats
        self.op_timeout = op_timeout

    def run(self, argv, env=None, kill_at=None, stdin=None) -> Run:
        """Run argv in its own process group. If kill_at (monotonic) passes
        while it runs, SIGKILL the whole group, like a crashed agent host."""
        if kill_at is not None and now() >= kill_at:
            return Run(killed=True)  # crashed between steps
        while True:
            try:
                p = subprocess.Popen(argv, env=env or self.env, process_group=0,
                                     stdin=subprocess.PIPE if stdin is not None else subprocess.DEVNULL,
                                     stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                break
            except OSError as e:  # EAGAIN under the per-user process limit
                if e.errno in (11, 35, 12):
                    self.stats.inc("spawn_retries")
                    time.sleep(0.05 + random.random() * 0.2)
                    continue
                raise
        hard = now() + self.op_timeout
        limit = min(hard, kill_at) if kill_at is not None else hard
        try:
            out, err = p.communicate(input=stdin, timeout=max(0.0, limit - now()))
        except subprocess.TimeoutExpired:
            try:
                os.killpg(p.pid, signal.SIGKILL)
            except (ProcessLookupError, PermissionError):  # macOS: EPERM once the group is all zombies
                pass
            p.communicate()
            if kill_at is not None and limit == kill_at:
                return Run(killed=True)
            return Run(rc=-9, err="operation timed out", timed_out=True)
        return Run(p.returncode, out.decode("utf-8", "replace"), err.decode("utf-8", "replace"))


def check(r: Run, what: str) -> Run:
    if r.rc != 0 or r.killed:
        raise RuntimeError(f"{what} failed (rc={r.rc}): {r.err.strip()[:500]}")
    return r


# --------------------------------------------------------- workload content

def gen_line(rng) -> str:
    return "  " + " ".join(rng.choice(WORDS) for _ in range(rng.randint(4, 10))) + ";"


def make_template(dst: str, files: int, kb: int, seed: int) -> None:
    """A small deterministic React/Vite-like app."""
    rng = random.Random(f"template-{seed}")
    os.makedirs(dst)
    per = max(256, kb * 1024 // max(1, files))
    paths = ["package.json", "README.md", "index.html", "src/main.tsx", "src/App.tsx"]
    i = 0
    while len(paths) < files - 1:
        paths.append(f"src/components/C{i:02d}.tsx" if i % 3 else f"src/lib/util{i:02d}.ts")
        i += 1
    for rel in paths:
        p = os.path.join(dst, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        lines, size = [f"// {rel}"], 0
        while size < per:
            lines.append(gen_line(rng))
            size += len(lines[-1]) + 1
        with open(p, "w") as f:
            f.write("\n".join(lines) + "\n")
    os.makedirs(os.path.join(dst, "public"), exist_ok=True)
    with open(os.path.join(dst, "public", "logo.bin"), "wb") as f:
        f.write(rng.randbytes(4096))
    with open(os.path.join(dst, LEDGER), "w") as f:
        f.write("# commits recorded by the fleet benchmark\n")


def text_files(ws: str):
    res = []
    for dirpath, dirnames, filenames in os.walk(ws):
        dirnames[:] = sorted(d for d in dirnames if d != ".git")
        for f in sorted(filenames):
            if f in (".git", LEDGER) or f.endswith(".bin"):
                continue
            res.append(os.path.relpath(os.path.join(dirpath, f), ws))
    return res


def apply_edit(ws: str, project: str, k: int, seed: int) -> None:
    """Deterministic agent edit: 1–5 files touched, occasional add/delete,
    plus one ledger line that proves this commit's content landed."""
    rng = random.Random(f"{seed}|{project}|{k}")
    files = text_files(ws)
    for rel in rng.sample(files, min(rng.randint(1, 5), len(files))):
        p = os.path.join(ws, rel)
        with open(p) as f:
            lines = f.read().split("\n")
        r, line = rng.random(), gen_line(rng)
        if r < 0.6 and lines:
            lines[rng.randrange(len(lines))] = line
        elif r < 0.9:
            lines.insert(len(lines) - 1, line)
        else:
            lines.insert(rng.randrange(len(lines) + 1), line)
        with open(p, "w") as f:
            f.write("\n".join(lines))
    if rng.random() < 0.05:
        p = os.path.join(ws, "src", "gen", f"f{k:04d}.ts")
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, "w") as f:
            f.write("\n".join(gen_line(rng) for _ in range(rng.randint(5, 40))) + "\n")
    if rng.random() < 0.03:
        gen = [f for f in files if f.startswith(os.path.join("src", "gen"))]
        if gen:
            os.remove(os.path.join(ws, rng.choice(gen)))
    with open(os.path.join(ws, LEDGER), "a") as f:
        f.write(f"{project} k={k}\n")


# ------------------------------------------------------------- op results

@dataclass
class OpResult:
    ok: bool = False
    sha: str = ""
    killed: bool = False
    retry: bool = False      # retryable (lock busy, head moved)
    refresh: bool = False    # re-read state before retrying
    err: str = ""


def from_run(r: Run) -> OpResult | None:
    if r.killed:
        return OpResult(killed=True)
    if r.timed_out:
        return OpResult(err=r.err)
    return None


@dataclass
class Agent:
    idx: int
    projects: list
    env: dict
    heads: dict = field(default_factory=dict)
    rng: random.Random = None

    @property
    def name(self):
        return f"a{self.idx:04d}"


# ------------------------------------------------------------------ systems

class System:
    name = "?"
    label = "?"
    janitor = False  # plain git leaves *.lock files behind when killed

    def __init__(self, cfg, work, runner: Runner, stats: Stats):
        self.cfg, self.work, self.r, self.stats = cfg, work, runner, stats
        self.root = os.path.join(work, self.name)
        self.initial = {}

    # git argv prefix for read-only inspection of project p
    def git(self, p):
        raise NotImplementedError

    def treeish(self, sha, p):
        return sha

    def git_ok(self, r: Run, what: str) -> OpResult:
        """Classify a failed plain-git step."""
        text = r.err + r.out
        if LOCK_ERR_RE.search(text):
            self.stats.inc("lock_retries")
            if self.janitor:
                self.clean_stale_locks(text)
            return OpResult(retry=True, err=text)
        self.stats.error(f"{what}: {text}")
        return OpResult(err=text)

    def clean_stale_locks(self, text):
        for path in set(LOCK_RE.findall(text)):
            try:
                age = time.time() - os.stat(path).st_mtime
            except OSError:
                continue
            if age > self.cfg.stale_lock_seconds:
                try:
                    os.remove(path)
                    self.stats.inc("stale_locks_removed")
                except OSError:
                    pass

    # git-family commit: add, commit, read head
    def git_commit(self, p, msg, kill_at, add_argv, commit_argv, head_argv):
        r = self.r.run(add_argv, kill_at=kill_at)
        if (x := from_run(r)):
            return x
        if r.rc != 0:
            return self.git_ok(r, "add")
        r = self.r.run(commit_argv + ["-m", msg] + self.commit_paths(p), kill_at=kill_at)
        if (x := from_run(r)):
            return x
        if r.rc != 0 and not NOTHING_RE.search(r.out + r.err):
            return self.git_ok(r, "commit")
        r = self.r.run(head_argv, kill_at=kill_at)
        if (x := from_run(r)):
            return x
        if r.rc != 0:
            return self.git_ok(r, "rev-parse")
        return OpResult(ok=True, sha=r.out.strip())

    def commit_paths(self, p):
        return []


class Clade(System):
    name, label = "clade", "GitClade store"

    def __init__(self, *a):
        super().__init__(*a)
        self.gitdir = os.path.join(self.root, ".store", "repo.git")

    def env(self, actor):
        e = dict(self.r.env, CLADE_ROOT=self.root, CLADE_ACTOR=f"agent:{actor}")
        return e

    def cmd(self, *args):
        return [self.cfg.clade, "--json", "-q", *args]

    def ws(self, p):
        return os.path.join(self.root, "apps", p)

    def git(self, p):
        return ["git", "--git-dir", self.gitdir]

    def setup(self, template, projects):
        env = self.env("setup")
        check(self.r.run(self.cmd("init"), env=env), "clade init")
        first = projects[0]
        shutil.copytree(template, self.ws(first))
        r = check(self.r.run(self.cmd("create", f"apps/{first}", "--adopt", "-m", "Template"), env=env),
                  "clade create")
        self.initial[first] = json.loads(r.out.splitlines()[0])["head"]

        def fork(p):
            r = check(self.r.run(self.cmd("fork", f"apps/{first}", f"apps/{p}"), env=env), f"fork {p}")
            return p, json.loads(r.out.splitlines()[0])["head"]

        with cf.ThreadPoolExecutor(self.cfg.setup_jobs) as ex:
            for p, h in ex.map(fork, projects[1:]):
                self.initial[p] = h

    def _err_code(self, err):
        for line in err.splitlines():
            try:
                return json.loads(line)["error"]["code"]
            except Exception:
                continue
        return ""

    def _head(self, ag, p, kill_at):
        r = self.r.run(self.cmd("info", f"apps/{p}"), env=ag.env, kill_at=kill_at)
        if (x := from_run(r)):
            return x
        if r.rc != 0:
            self.stats.error(f"info: {r.err}")
            return OpResult(err=r.err)
        ag.heads[p] = json.loads(r.out.splitlines()[0])["head"]
        return None

    def _write(self, ag, p, argv, kill_at, refresh):
        if refresh or p not in ag.heads:
            if (x := self._head(ag, p, kill_at)):
                return x
        r = self.r.run(argv + ["--expected-head", ag.heads[p]], env=ag.env, kill_at=kill_at)
        if (x := from_run(r)):
            return x
        if r.rc == 0:
            ag.heads[p] = json.loads(r.out.splitlines()[0])["head"]
            return OpResult(ok=True, sha=ag.heads[p])
        code = self._err_code(r.err)
        if r.rc in (3, 130):
            self.stats.inc("head_moved" if code == "HEAD_MOVED" else "lock_retries")
            return OpResult(retry=True, refresh=code == "HEAD_MOVED", err=r.err)
        self.stats.error(f"{argv[3]}: {r.err}")
        return OpResult(err=r.err)

    def commit(self, ag, p, msg, kill_at, recovering):
        return self._write(ag, p, self.cmd("commit", f"apps/{p}", "-m", msg), kill_at, recovering)

    def restore(self, ag, p, sha, msg, kill_at, recovering):
        argv = self.cmd("restore", f"apps/{p}", "--rev", sha, "-m", msg)
        if recovering:  # an interrupted restore may have half-updated the workspace
            argv.append("--discard")
        return self._write(ag, p, argv, kill_at, recovering)

    def heads(self, projects):
        r = check(self.r.run(["git", "--git-dir", self.gitdir, "for-each-ref",
                              "--format=%(refname) %(objectname)", "refs/heads/projects/apps/"]), "for-each-ref")
        res = {}
        for line in r.out.splitlines():
            ref, sha = line.split()
            proj, _, branch = ref[len("refs/heads/projects/apps/"):].partition("/_b/")
            if branch == "main":
                res[proj] = sha
        return {p: res.get(p) for p in projects}

    def groups(self, heads):
        return [(self.git(None), dict(heads))]

    def git_dirs(self):
        return [self.gitdir]

    def maintain(self):
        check(self.r.run(self.cmd("maintain", "--full"), env=self.env("maint")), "clade maintain")


class GitFamily(System):
    janitor = True

    def init_repo(self, path, bare=False):
        check(self.r.run(["git", "init", "-q", "-b", "main", "--template=", path]), "git init")
        for k, v in self.cfg.git_config:
            check(self.r.run(["git", "-C", path, "config", k, v]), "git config")

    def own_locks(self, p):
        """Lock files only this project's agent can hold. After its own crash
        the agent may delete them at once; shared locks need the janitor."""
        return []

    def after_crash(self, p):
        for path in self.own_locks(p):
            try:
                os.remove(path)
                self.stats.inc("own_locks_removed")
            except FileNotFoundError:
                pass

    def commit(self, ag, p, msg, kill_at, recovering):
        if recovering:
            self.after_crash(p)
        g = ["git", "-C", self.ws(p)]
        return self.git_commit(p, msg, kill_at, g + ["add", "-A"] + self.add_paths(p),
                               g + ["commit", "-q"], self.head_argv(p))

    def restore(self, ag, p, sha, msg, kill_at, recovering):
        if recovering:
            self.after_crash(p)
        g = ["git", "-C", self.ws(p)]
        r = self.r.run(g + ["restore", f"--source={sha}", "--staged", "--worktree", "--", "."],
                       kill_at=kill_at)
        if (x := from_run(r)):
            return x
        if r.rc != 0:
            return self.git_ok(r, "restore")
        return self.git_commit(p, msg, kill_at, g + ["add", "-A"] + self.add_paths(p),
                               g + ["commit", "-q"], self.head_argv(p))

    def add_paths(self, p):
        return []

    def head_argv(self, p):
        return ["git", "-C", self.ws(p), "rev-parse", "HEAD"]

    def git(self, p):
        return ["git", "-C", self.ws(p)]

    def maintain_dir(self, path):
        check(self.r.run(["git", "-C", path, "-c", "pack.window=250", "-c", "pack.depth=50",
                          "gc", "-q"]), f"gc {path}")


class Repos(GitFamily):
    name, label = "repos", "Independent git repos"

    def ws(self, p):
        return os.path.join(self.root, p)

    def setup(self, template, projects):
        os.makedirs(self.root)

        def one(p):
            shutil.copytree(template, self.ws(p))
            self.init_repo(self.ws(p))
            g = ["git", "-C", self.ws(p)]
            check(self.r.run(g + ["add", "-A"]), "add")
            check(self.r.run(g + ["commit", "-q", "-m", "Template"]), "commit")
            return p, check(self.r.run(g + ["rev-parse", "HEAD"]), "rev-parse").out.strip()

        with cf.ThreadPoolExecutor(self.cfg.setup_jobs) as ex:
            self.initial.update(ex.map(one, projects))

    def own_locks(self, p):
        g = os.path.join(self.ws(p), ".git")
        return [os.path.join(g, "index.lock"), os.path.join(g, "HEAD.lock"),
                os.path.join(g, "refs", "heads", "main.lock")]

    def heads(self, projects):
        def one(p):
            r = self.r.run(["git", "-C", self.ws(p), "rev-parse", "HEAD"])
            return p, r.out.strip() if r.rc == 0 else None
        with cf.ThreadPoolExecutor(self.cfg.setup_jobs) as ex:
            return dict(ex.map(one, projects))

    def groups(self, heads):
        return [(self.git(p), {p: h}) for p, h in heads.items()]

    def git_dirs(self):
        return [os.path.join(self.ws(p), ".git") for p in sorted(os.listdir(self.root))]

    def maintain(self):
        with cf.ThreadPoolExecutor(self.cfg.setup_jobs) as ex:
            list(ex.map(self.maintain_dir, [self.ws(p) for p in sorted(os.listdir(self.root))]))


class Worktrees(GitFamily):
    name, label = "worktrees", "Git worktrees"

    def __init__(self, *a):
        super().__init__(*a)
        self.base = os.path.join(self.root, "_base")

    def ws(self, p):
        return os.path.join(self.root, p)

    def setup(self, template, projects):
        os.makedirs(self.root)
        shutil.copytree(template, self.base)
        self.init_repo(self.base)
        g = ["git", "-C", self.base]
        check(self.r.run(g + ["add", "-A"]), "add")
        check(self.r.run(g + ["commit", "-q", "-m", "Template"]), "commit")
        head = check(self.r.run(g + ["rev-parse", "HEAD"]), "rev-parse").out.strip()

        def one(p):
            for _ in range(200):
                r = self.r.run(g + ["worktree", "add", "-q", "-b", p, self.ws(p), "main"])
                if r.rc == 0:
                    return p, head
                if not LOCK_ERR_RE.search(r.err):
                    check(r, f"worktree add {p}")
                time.sleep(0.05 * random.random())
            raise RuntimeError(f"worktree add {p}: lock contention")

        with cf.ThreadPoolExecutor(self.cfg.setup_jobs) as ex:
            self.initial.update(ex.map(one, projects))

    def own_locks(self, p):
        g = os.path.join(self.base, ".git")
        return [os.path.join(g, "worktrees", p, "index.lock"), os.path.join(g, "worktrees", p, "HEAD.lock"),
                os.path.join(g, "refs", "heads", p + ".lock")]

    def heads(self, projects):
        r = check(self.r.run(["git", "-C", self.base, "for-each-ref",
                              "--format=%(refname:short) %(objectname)", "refs/heads/"]), "for-each-ref")
        res = dict(line.split() for line in r.out.splitlines())
        return {p: res.get(p) for p in projects}

    def groups(self, heads):
        return [(["git", "-C", self.base], dict(heads))]

    def git_dirs(self):
        return [os.path.join(self.base, ".git")]

    def maintain(self):
        self.maintain_dir(self.base)


class Monorepo(GitFamily):
    name, label = "monorepo", "Conventional monorepo"

    def ws(self, p):
        return os.path.join(self.root, "apps", p)

    def git(self, p):
        return ["git", "-C", self.root]

    def treeish(self, sha, p):
        return f"{sha}:apps/{p}"

    def setup(self, template, projects):
        os.makedirs(os.path.join(self.root, "apps"))
        with cf.ThreadPoolExecutor(self.cfg.setup_jobs) as ex:
            list(ex.map(lambda p: shutil.copytree(template, self.ws(p)), projects))
        self.init_repo(self.root)
        for k, v in (("feature.manyFiles", "true"), ("core.untrackedCache", "true")):
            check(self.r.run(["git", "-C", self.root, "config", k, v]), "config")
        g = ["git", "-C", self.root]
        check(self.r.run(g + ["add", "-A"]), "add")
        check(self.r.run(g + ["commit", "-q", "-m", "Import apps"]), "commit")
        head = check(self.r.run(g + ["rev-parse", "HEAD"]), "rev-parse").out.strip()
        self.initial = {p: head for p in projects}

    def commit(self, ag, p, msg, kill_at, recovering):
        g = ["git", "-C", self.root]
        return self.git_commit(p, msg, kill_at, g + ["add", "-A", "--", f"apps/{p}"],
                               g + ["commit", "-q"], self.head_argv(p))

    def commit_paths(self, p):
        return ["--", f"apps/{p}"]  # pathspec commit: only this app, even if others staged

    def head_argv(self, p):
        return ["git", "-C", self.root, "log", "-1", "--format=%H", "--", f"apps/{p}"]

    def restore(self, ag, p, sha, msg, kill_at, recovering):
        g = ["git", "-C", self.root]
        r = self.r.run(g + ["restore", f"--source={sha}", "--staged", "--worktree", "--", f"apps/{p}"],
                       kill_at=kill_at)
        if (x := from_run(r)):
            return x
        if r.rc != 0:
            return self.git_ok(r, "restore")
        return self.git_commit(p, msg, kill_at, g + ["add", "-A", "--", f"apps/{p}"],
                               g + ["commit", "-q"], self.head_argv(p))

    def heads(self, projects):
        h = check(self.r.run(["git", "-C", self.root, "rev-parse", "HEAD"]), "rev-parse").out.strip()
        return {p: h for p in projects}

    def groups(self, heads):
        return [(["git", "-C", self.root], dict(heads))]

    def git_dirs(self):
        return [os.path.join(self.root, ".git")]

    def maintain(self):
        self.maintain_dir(self.root)


SYSTEMS = {c.name: c for c in (Clade, Repos, Worktrees, Monorepo)}


# ------------------------------------------------------------------- driver

class Bench:
    def __init__(self, cfg, sysobj: System, stats: Stats):
        self.cfg, self.s, self.stats = cfg, sysobj, stats
        self.records = []        # (project, k, sha)
        self.latencies = []      # commit latency (s)
        self.ends = []           # commit completion time (monotonic)
        self.recoveries = []     # time from kill to successful op (s)
        self.unrecovered = []    # ops that never succeeded after a kill
        self.failed = []         # ops that failed without a kill
        self.restore_lat = []
        self.restore_fail = []
        self.restores_ok = 0
        self.stop_at = None
        self.lock = threading.Lock()

    # one logical operation, with kill injection, recovery and retries
    def op(self, ag: Agent, fn):
        t0 = now()
        kill_at = None
        if ag.rng.random() < self.cfg.kill_rate:
            kill_at = t0 + ag.rng.uniform(0, self.cfg.kill_window)
            self.stats.inc("kills_scheduled")
        killed_t, recovering, attempt = None, False, 0
        deadline = t0 + self.cfg.op_timeout
        while True:
            attempt += 1
            res: OpResult = fn(kill_at, recovering)
            if res.killed:
                self.stats.inc("kills_landed")
                killed_t, kill_at, recovering = now(), None, True
                continue
            if res.ok:
                if killed_t is not None:
                    self.recoveries.append(now() - killed_t)
                return res, now() - t0
            if res.retry and now() < deadline:
                recovering = recovering or res.refresh
                time.sleep(min(1.0, 0.005 * 2 ** min(attempt, 8)) * (0.5 + random.random()))
                continue
            if res.retry:
                res.err = f"gave up after {self.cfg.op_timeout:.0f} s of retries: {res.err}"
                self.stats.error(res.err)
            if killed_t is not None:
                self.unrecovered.append(res.err[:300])
            else:
                self.failed.append(res.err[:300])
            return res, now() - t0

    def agent_commits(self, ag: Agent):
        for k in range(self.cfg.commits):
            if now() >= self.stop_at:
                self.stats.inc("stopped_by_budget")
                return
            p = ag.projects[k % len(ag.projects)]
            apply_edit(self.s.ws(p), p, k, self.cfg.seed)
            msg = f"{ag.name} change {k} to {p}"
            res, lat = self.op(ag, lambda ka, rec: self.s.commit(ag, p, msg, ka, rec))
            if res.ok:
                with self.lock:
                    self.records.append((p, k, res.sha))
                    self.latencies.append(lat)
                    self.ends.append(now())

    def agent_restores(self, ag: Agent, by_project):
        for i in range(self.cfg.restores):
            if now() >= self.stop_at:
                return
            p = ag.rng.choice(ag.projects)
            shas = [self.s.initial[p]] + by_project.get(p, [])
            target = ag.rng.choice(shas[:-1]) if len(shas) > 1 else shas[0]
            res, lat = self.op(ag, lambda ka, rec: self.s.restore(ag, p, target, f"{ag.name} restore {i}", ka, rec))
            if not res.ok:
                self.restore_fail.append(f"{p}: op failed: {res.err.strip()[:200]}")
                continue
            self.restore_lat.append(lat)
            problem = self.verify_restore(p, target, res.sha)
            if problem:
                self.restore_fail.append(f"{p}: {problem}")
            else:
                with self.lock:
                    self.restores_ok += 1

    def verify_restore(self, p, target, head):
        g = self.s.git(p)
        r = self.s.r.run(g + ["rev-parse", tree_of(self.s.treeish(target, p)),
                              tree_of(self.s.treeish(head, p))])
        if r.rc != 0:
            return f"rev-parse: {r.err.strip()[:200]}"
        t_target, t_head = r.out.split()
        if t_target != t_head:
            return "new head's tree differs from the restored revision"
        r = self.s.r.run(g + ["ls-tree", "-r", "-z", self.s.treeish(target, p)])
        if r.rc != 0:
            return f"ls-tree: {r.err.strip()[:200]}"
        want = {}
        for ent in r.out.split("\0"):
            if ent:
                meta, path = ent.split("\t", 1)
                want[path] = meta.split()[2]
        have = hash_workspace(self.s.ws(p))
        if have != want:
            diff = sorted(set(have.items()) ^ set(want.items()))[:3]
            return f"workspace differs from restored revision: {diff}"
        return None

    def run_agents(self, agents, fn, label):
        def guarded(a):
            try:
                fn(a)
            except Exception as e:  # a harness bug must show up in the report, not vanish
                self.stats.error(f"agent {a.name} crashed: {type(e).__name__}: {e}")
                self.failed.append(f"agent crashed: {e}")

        threads = [threading.Thread(target=guarded, args=(a,), daemon=True) for a in agents]
        stop = threading.Event()

        def progress():
            t0 = now()
            while not stop.wait(self.cfg.progress_every):
                n = len(self.latencies) if label == "commits" else self.restores_ok + len(self.restore_fail)
                log(f"  {self.s.name} {label}: {n} done, {n / (now() - t0):.1f}/s, "
                    f"kills={self.stats.c.get('kills_landed', 0)} failed={len(self.failed)}")

        pt = threading.Thread(target=progress, daemon=True)
        pt.start()
        for t in threads:
            t.start()
        for t in threads:
            t.join()
        stop.set()


def tree_of(treeish):
    return treeish if ":" in treeish else treeish + "^{tree}"


def ledger_spec(treeish):
    return treeish + ("/" if ":" in treeish else ":") + LEDGER + "\n"


def verify_commits(cfg, s: System, records, projects, runner: Runner):
    """Every reported commit must be reachable from its project's head, and
    its ledger line must be present in the head's tree."""
    heads = s.heads(projects)
    missing_heads = [p for p, h in heads.items() if not h]
    expected = {}
    for p, k, sha in records:
        expected.setdefault(p, {})[k] = sha

    unreachable, ledger_missing = set(), set()

    def check_group(group):
        g, hs = group
        live = {p: h for p, h in hs.items() if h}
        if not live:
            return set(), set()
        r = runner.run(g + ["rev-list", "--stdin"], stdin="\n".join(sorted(set(live.values()))).encode())
        reach = set(r.out.split()) if r.rc == 0 else set()
        bad_reach = {(p, k) for p in live for k, sha in expected.get(p, {}).items() if sha not in reach}
        order = sorted(live)
        spec = "".join(ledger_spec(s.treeish(live[p], p)) for p in order)
        r = subprocess.run(g + ["cat-file", "--batch"], input=spec.encode(), capture_output=True,
                           env=runner.env)
        bad_ledger, data, i = set(), r.stdout, 0
        for p in order:
            nl = data.index(b"\n", i)
            header = data[i:nl].split()
            i = nl + 1
            found = set()
            if len(header) == 3 and header[1] == b"blob":
                size = int(header[2])
                body = data[i:i + size].decode()
                i += size + 1
                found = {int(m) for m in re.findall(rf"^{re.escape(p)} k=(\d+)$", body, re.M)}
            bad_ledger |= {(p, k) for k in expected.get(p, {}) if k not in found}
        return bad_reach, bad_ledger

    with cf.ThreadPoolExecutor(cfg.setup_jobs) as ex:
        for br, bl in ex.map(check_group, s.groups(heads)):
            unreachable |= br
            ledger_missing |= bl
    lost = unreachable | ledger_missing
    return {"reported_commits": len(records), "lost_commits": len(lost),
            "unreachable_shas": len(unreachable), "ledger_lines_missing": len(ledger_missing),
            "projects_without_head": len(missing_heads),
            "examples": sorted(lost)[:5]}


def fsck_all(cfg, s: System, runner: Runner):
    bad_line = re.compile(r"^(error|missing|broken|corrupt|bad|fatal|invalid)", re.I)

    def one(d):
        r = runner.run(["git", "--git-dir", d, "fsck", "--full", "--strict", "--no-dangling", "--no-progress"])
        lines = [l for l in (r.out + r.err).splitlines() if bad_line.match(l.strip())]
        return d, r.rc, lines

    dirs = s.git_dirs()
    bad_repos, bad_objects, examples = 0, 0, []
    with cf.ThreadPoolExecutor(cfg.setup_jobs) as ex:
        for d, rc, lines in ex.map(one, dirs):
            if rc != 0 or lines:
                bad_repos += 1
                bad_objects += max(1, len(lines))
                examples.extend(f"{os.path.relpath(d, s.work)}: {l}" for l in lines[:2])
    return {"repositories_checked": len(dirs), "repositories_with_errors": bad_repos,
            "corrupted_objects": bad_objects, "examples": examples[:5]}


def run_system(cfg, name, template, base_env):
    work = os.path.join(cfg.workdir, "systems", name)
    if os.path.exists(work):
        shutil.rmtree(work)
    os.makedirs(work)
    stats = Stats()
    runner = Runner(base_env, stats, cfg.op_timeout)
    s: System = SYSTEMS[name](cfg, work, runner, stats)
    projects = [f"p{i:05d}" for i in range(cfg.projects)]
    res = {"system": name, "label": s.label}

    log(f"{name}: setup of {cfg.projects} projects")
    c0, t0 = children_cpu(), now()
    s.setup(template, projects)
    res["setup"] = {"seconds": now() - t0, "cpu_seconds": children_cpu() - c0}
    res["storage_after_setup"] = disk_usage(s.root)
    log(f"{name}: setup took {res['setup']['seconds']:.1f}s")

    agents = []
    for a in range(cfg.agents):
        env = dict(base_env)
        if name == "clade":
            env = s.env(f"a{a:04d}")
        ag = Agent(a, projects[a::cfg.agents], env, rng=random.Random(f"{cfg.seed}-agent-{a}"))
        if name == "clade":
            ag.heads = {p: s.initial[p] for p in ag.projects}
        agents.append(ag)

    b = Bench(cfg, s, stats)
    b.stop_at = now() + cfg.time_budget
    log(f"{name}: {cfg.agents} agents x {cfg.commits} commits")
    c0, sc0, t0 = children_cpu(), self_cpu(), now()
    b.run_agents(agents, b.agent_commits, "commits")
    wall = now() - t0
    cpu = children_cpu() - c0
    n = len(b.latencies)
    deciles = []
    if b.ends:
        span = max(b.ends) - t0
        for i in range(10):
            lo, hi = t0 + span * i / 10, t0 + span * (i + 1) / 10
            deciles.append(sum(1 for e in b.ends if lo <= e < hi or (i == 9 and e == hi)) / (span / 10))
    res["commits"] = {
        "target": cfg.agents * cfg.commits, "succeeded": n, "complete": n == cfg.agents * cfg.commits,
        "stopped_by_time_budget": stats.c.get("stopped_by_budget", 0) > 0,
        "wall_seconds": wall, "throughput_per_s": n / wall if wall else 0,
        "latency": lat_summary(b.latencies),
        "throughput_by_decile": deciles,
        "cpu_seconds": cpu, "cpu_ms_per_commit": cpu / n * 1000 if n else None,
        "avg_cores_busy": cpu / wall if wall else 0,
        "harness_cpu_seconds": self_cpu() - sc0,
        "failed_ops": len(b.failed),
    }
    res["storage_after_commits"] = disk_usage(s.root)
    log(f"{name}: {n} commits in {wall:.1f}s ({n / wall:.1f}/s)")

    log(f"{name}: verifying every reported commit")
    t0 = now()
    res["verify"] = verify_commits(cfg, s, b.records, projects, runner)
    res["verify"]["seconds"] = now() - t0

    by_project = {}
    for p, k, sha in sorted(b.records, key=lambda x: x[1]):
        by_project.setdefault(p, []).append(sha)
    log(f"{name}: {cfg.agents * cfg.restores} restorations")
    b.stop_at = now() + cfg.time_budget
    t0 = now()
    b.run_agents(agents, lambda ag: b.agent_restores(ag, by_project), "restores")
    res["restores"] = {"attempted": b.restores_ok + len(b.restore_fail), "succeeded": b.restores_ok,
                       "failed": len(b.restore_fail), "examples": b.restore_fail[:5],
                       "wall_seconds": now() - t0, "latency": lat_summary(b.restore_lat)}

    res["recovery"] = {
        "kill_rate": cfg.kill_rate,
        "kills_scheduled": stats.c.get("kills_scheduled", 0),
        "kills_landed": stats.c.get("kills_landed", 0),
        "recovered": len(b.recoveries), "unrecovered": len(b.unrecovered),
        "unrecovered_examples": b.unrecovered[:5],
        "recovery_latency": lat_summary(b.recoveries),
        "stale_locks_removed_by_janitor": stats.c.get("stale_locks_removed", 0),
        "own_locks_removed_after_crash": stats.c.get("own_locks_removed", 0),
    }
    res["contention"] = {k: stats.c.get(k, 0) for k in ("lock_retries", "head_moved", "spawn_retries")}
    res["failed_examples"] = b.failed[:5]
    res["error_messages"] = sorted(stats.errors.items(), key=lambda x: -x[1])[:8]

    log(f"{name}: fsck")
    t0 = now()
    res["fsck"] = fsck_all(cfg, s, runner)
    res["fsck"]["seconds"] = now() - t0

    if not cfg.skip_maintain:
        log(f"{name}: maintenance")
        c0, t0 = children_cpu(), now()
        s.maintain()
        res["maintain"] = {"seconds": now() - t0, "cpu_seconds": children_cpu() - c0}
        res["storage_after_maintain"] = disk_usage(s.root)

    if not cfg.keep:
        shutil.rmtree(work, ignore_errors=True)
    return res


# ------------------------------------------------------------------- report

def mib(b):
    return f"{b / 2 ** 20:,.1f} MiB" if b is not None else "–"


def ms(v):
    return f"{v:,.0f}" if v is not None else "–"


def render(cfg, meta, results):
    names = [r["system"] for r in results]
    head = "| Metric | Target | " + " | ".join(r["label"] for r in results) + " |"
    sep = "|---|---|" + "---|" * len(results)
    L = [f"# Extreme fleet benchmark ({cfg.preset or 'custom'})", "",
         f"{meta['started']} · {meta['machine']} · {meta['git']} · clade {meta['clade_version']}", "",
         f"{cfg.projects:,} projects, {cfg.agents} concurrent agents, {cfg.commits} commits per agent "
         f"({cfg.agents * cfg.commits:,} total), kill rate {cfg.kill_rate:.1%} "
         f"(SIGKILL of the whole process group within {cfg.kill_window * 1000:.0f} ms of an op starting), "
         f"{cfg.restores} restorations per agent, time budget {cfg.time_budget:,.0f} s per phase.", "",
         "## Targets", "", head, sep]

    def row(label, target, fn, ok=None):
        cells = []
        for r in results:
            v = fn(r)
            mark = ""
            if ok is not None:
                mark = " PASS" if ok(r) else " FAIL"
            cells.append(f"{v}{mark}")
        L.append(f"| {label} | {target} | " + " | ".join(cells) + " |")

    row("Independent projects", f"{cfg.projects:,}", lambda r: f"{cfg.projects:,}")
    row("Concurrent agents", f"{cfg.agents}", lambda r: f"{cfg.agents}")
    row("Commits per agent", f"{cfg.commits}", lambda r: f"{r['commits']['succeeded'] / cfg.agents:.1f}")
    row("Total commits", f"{cfg.agents * cfg.commits:,}", lambda r: f"{r['commits']['succeeded']:,}",
        lambda r: r["commits"]["complete"])
    row("Lost commits", "0", lambda r: f"{r['verify']['lost_commits']:,}",
        lambda r: r["verify"]["lost_commits"] == 0)
    row("Corrupted objects", "0", lambda r: f"{r['fsck']['corrupted_objects']:,}",
        lambda r: r["fsck"]["corrupted_objects"] == 0)
    row("Failed restorations", "0", lambda r: f"{r['restores']['failed']:,} / {r['restores']['attempted']:,}",
        lambda r: r["restores"]["failed"] == 0)

    def table(title, cols, rowfn, note=None):
        L.extend(["", f"## {title}", ""])
        if note:
            L.extend([note, ""])
        L.append("| System | " + " | ".join(cols) + " |")
        L.append("|---|" + "---:|" * len(cols))
        for r in results:
            L.append(f"| {r['label']} | " + " | ".join(rowfn(r)) + " |")

    def lat(r, key="commits"):
        l = r[key]["latency"]
        return [ms(l.get("p50_ms")), ms(l.get("p95_ms")), ms(l.get("p99_ms")), ms(l.get("max_ms"))]

    table("Throughput and commit latency", ["commits/s", "wall s", "p50 ms", "p95 ms", "p99 ms", "max ms",
                                            "failed ops", "lock retries"],
          lambda r: [f"{r['commits']['throughput_per_s']:.1f}", f"{r['commits']['wall_seconds']:.0f}", *lat(r),
                     str(r["commits"]["failed_ops"]), f"{r['contention']['lock_retries']:,}"],
          "Latency is per logical commit as the agent sees it: edit excluded; lock waits, retries "
          "and crash recovery included.")
    table("Throughput over the run (commits/s per tenth of the run)", ["first", "middle", "last"],
          lambda r: [f"{d[0]:.1f}" if (d := r["commits"]["throughput_by_decile"]) else "–",
                     f"{d[5]:.1f}" if d else "–", f"{d[-1]:.1f}" if d else "–"])
    table("CPU", ["CPU s (children)", "CPU ms / commit", "avg cores busy", "harness CPU s"],
          lambda r: [f"{r['commits']['cpu_seconds']:,.0f}", ms(r["commits"]["cpu_ms_per_commit"]),
                     f"{r['commits']['avg_cores_busy']:.1f}", f"{r['commits']['harness_cpu_seconds']:,.0f}"],
          "User + system CPU of every process the harness started during the commit phase "
          "(git, clade and their children).")

    def growth(r):
        a, b = r["storage_after_setup"]["git_bytes"], r["storage_after_commits"]["git_bytes"]
        n = max(1, r["commits"]["succeeded"])
        m = r.get("storage_after_maintain", {})
        return [mib(a), mib(b), f"{(b - a) / n / 1024:,.1f} KiB", mib(m.get("git_bytes")),
                f"{r['storage_after_commits']['git_files']:,}", mib(r["storage_after_commits"]["workspace_bytes"]),
                f"{r.get('maintain', {}).get('seconds', 0):,.0f}"]

    table("Storage", ["VCS after setup", "after commits", "growth / commit", "after maintenance",
                      "VCS files", "workspaces", "maintain s"], growth,
          "Bytes on disk (allocated blocks). VCS = .git or .store. Maintenance: "
          "`clade maintain --full` vs `git gc` with the same window/depth (250/50).")

    table("Crash recovery", ["kills landed", "recovered", "unrecovered", "recovery p50 ms", "p95 ms", "max ms",
                             "own locks deleted", "stale locks deleted"],
          lambda r: [str(r["recovery"]["kills_landed"]), str(r["recovery"]["recovered"]),
                     str(r["recovery"]["unrecovered"]),
                     ms(r["recovery"]["recovery_latency"].get("p50_ms")),
                     ms(r["recovery"]["recovery_latency"].get("p95_ms")),
                     ms(r["recovery"]["recovery_latency"].get("max_ms")),
                     str(r["recovery"]["own_locks_removed_after_crash"]),
                     str(r["recovery"]["stale_locks_removed_by_janitor"])],
          "A kill takes down the whole process group mid-operation. Recovery: clade re-reads the "
          "head and retries (restore adds `--discard`), with no lock cleanup. Plain git: the crashed agent "
          "deletes the lock files only it can hold (its index, HEAD and branch locks; none in the "
          "monorepo, where every lock is shared), then retries; a janitor deletes any other "
          f"`*.lock` older than {cfg.stale_lock_seconds:.0f} s that blocks a command. Recovery time runs "
          "from the kill to the operation's success.")
    table("Restorations", ["attempted", "succeeded", "failed", "p50 ms", "p95 ms", "p99 ms", "max ms"],
          lambda r: [str(r["restores"]["attempted"]), str(r["restores"]["succeeded"]),
                     str(r["restores"]["failed"]), *lat(r, "restores")],
          "Each restore goes back to a random earlier commit of the agent's project, then the "
          "workspace is hashed and compared blob-for-blob with that revision, and the new head's "
          "tree must equal it.")
    table("Integrity", ["repos fsck'd", "repos with errors", "bad objects", "reported commits",
                        "unreachable", "ledger lines missing", "setup s"],
          lambda r: [f"{r['fsck']['repositories_checked']:,}", str(r["fsck"]["repositories_with_errors"]),
                     str(r["fsck"]["corrupted_objects"]), f"{r['verify']['reported_commits']:,}",
                     str(r["verify"]["unreachable_shas"]), str(r["verify"]["ledger_lines_missing"]),
                     f"{r['setup']['seconds']:,.0f}"],
          "Lost commit = a commit the tool reported as successful whose SHA is not reachable from its "
          "project's head, or whose ledger line is missing from the head's tree.")

    errs = [(r["label"], m, c) for r in results for m, c in r["error_messages"]]
    if errs:
        L.extend(["", "## Most frequent errors", ""])
        for label, m, c in errs:
            L.append(f"- {label} ×{c}: `{m[:200]}`")
    L.extend(["", "Raw numbers: `results.json` in this folder.", ""])
    return "\n".join(L)


# --------------------------------------------------------------------- main

def preflight(cfg, template_bytes):
    free = shutil.disk_usage(cfg.workdir).free
    # Independent repos are the largest: workspace + a .git holding a copy and the history.
    need = cfg.projects * template_bytes * 3 + cfg.agents * cfg.commits * 8 * 4096
    log(f"free disk {free / 2 ** 30:.1f} GiB, estimated peak need {need / 2 ** 30:.1f} GiB per system")
    if need > free and not cfg.force:
        sys.exit("not enough free disk for one system at a time (use --force to try anyway)")
    try:
        nproc = int(subprocess.run(["sysctl", "-n", "kern.maxprocperuid"], capture_output=True, text=True).stdout)
    except ValueError:
        nproc = resource.getrlimit(resource.RLIMIT_NPROC)[0]
    if nproc and cfg.agents * 3 > nproc * 0.8:
        log(f"warning: {cfg.agents} agents may spawn ~{cfg.agents * 3} processes; per-user limit is {nproc}. "
            "Spawn failures are retried and counted.")
    soft, hard = resource.getrlimit(resource.RLIMIT_NOFILE)
    want = min(hard, max(soft, cfg.agents * 8 + 1024))
    if want > soft:
        resource.setrlimit(resource.RLIMIT_NOFILE, (want, hard))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--preset", choices=PRESETS, default=None)
    ap.add_argument("--projects", type=int)
    ap.add_argument("--agents", type=int)
    ap.add_argument("--commits", type=int, help="commits per agent")
    ap.add_argument("--restores", type=int, help="restorations per agent")
    ap.add_argument("--systems", default="clade,repos,worktrees,monorepo")
    ap.add_argument("--kill-rate", type=float, default=0.01, help="fraction of ops SIGKILLed (default 0.01)")
    ap.add_argument("--kill-window", type=float, default=0.25, help="kill within this many s of op start")
    ap.add_argument("--stale-lock-seconds", type=float, default=10.0, help="git janitor: lock age to delete")
    ap.add_argument("--time-budget", type=float, default=3600, help="max s for each phase per system")
    ap.add_argument("--op-timeout", type=float, default=600, help="give up on one op after this many s")
    ap.add_argument("--template-files", type=int, default=40)
    ap.add_argument("--template-kb", type=int, default=120)
    ap.add_argument("--setup-jobs", type=int, default=os.cpu_count() or 8)
    ap.add_argument("--seed", type=int, default=1)
    ap.add_argument("--workdir", default=os.path.join(tempfile.gettempdir(), "clade-fleet-bench"))
    ap.add_argument("--out", default=None, help="results folder (default benchmarks/extreme/results/<time>)")
    ap.add_argument("--clade", default=None, help="clade binary (default: build from this repo)")
    ap.add_argument("--git-path", default=None, help="folder holding the git to use (default: the real git "
                                                      "behind macOS's /usr/bin/git shim, else PATH)")
    ap.add_argument("--progress-every", type=float, default=15)
    ap.add_argument("--skip-maintain", action="store_true")
    ap.add_argument("--keep", action="store_true", help="keep each system's data")
    ap.add_argument("--force", action="store_true")
    cfg = ap.parse_args()
    base = PRESETS[cfg.preset or "smoke"]
    for k, v in base.items():
        if getattr(cfg, k) is None:
            setattr(cfg, k, v)
    if cfg.projects < cfg.agents:
        sys.exit("--projects must be at least --agents (each agent owns its own projects)")
    for n in cfg.systems.split(","):
        if n not in SYSTEMS:
            sys.exit(f"unknown system {n!r}; choose from {', '.join(SYSTEMS)}")
    cfg.git_config = [("core.fsync", "committed"), ("core.fsyncMethod", "fsync"),  # same durability as clade
                      ("gc.autoDetach", "false"),  # count auto-gc CPU, as clade counts auto-maintain
                      ("user.name", "Fleet Agent"), ("user.email", "agent@fleet.invalid"),
                      ("core.hooksPath", "/dev/null")]
    os.makedirs(cfg.workdir, exist_ok=True)
    cfg.workdir = os.path.realpath(cfg.workdir)

    git_dir = cfg.git_path
    if git_dir is None and sys.platform == "darwin":
        r = subprocess.run(["xcrun", "-f", "git"], capture_output=True, text=True)
        if r.returncode == 0:
            git_dir = os.path.dirname(r.stdout.strip())
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GIT_", "CLADE_"))}
    if git_dir:
        env["PATH"] = git_dir + os.pathsep + env.get("PATH", "")
    env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null", GIT_TERMINAL_PROMPT="0",
               GIT_AUTHOR_NAME="Fleet Agent", GIT_AUTHOR_EMAIL="agent@fleet.invalid",
               GIT_COMMITTER_NAME="Fleet Agent", GIT_COMMITTER_EMAIL="agent@fleet.invalid")

    if cfg.clade is None:
        cfg.clade = os.path.join(cfg.workdir, "bin", "clade")
        log("building clade")
        subprocess.run(["go", "build", "-o", cfg.clade, "./cmd/clade"], cwd=REPO, check=True)
    cfg.clade = os.path.realpath(cfg.clade)

    template = os.path.join(cfg.workdir, "template")
    if os.path.exists(template):
        shutil.rmtree(template)
    make_template(template, cfg.template_files, cfg.template_kb, cfg.seed)
    tbytes = disk_usage(template)["workspace_bytes"]
    preflight(cfg, tbytes)

    stamp = dt.datetime.now(dt.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    out = cfg.out or os.path.join(HERE, "results", f"{stamp}-{cfg.preset or 'custom'}")
    os.makedirs(out, exist_ok=True)
    gitv = subprocess.run(["git", "--version"], capture_output=True, text=True, env=env).stdout.strip()
    cv = subprocess.run(["git", "-C", REPO, "describe", "--always", "--dirty"], capture_output=True,
                        text=True).stdout.strip()
    meta = {"started": stamp, "git": gitv, "clade_version": cv,
            "machine": f"{platform.system()} {platform.release()} {platform.machine()}, "
                       f"{os.cpu_count()} CPUs",
            "template_bytes_on_disk": tbytes,
            "config": {k: v for k, v in vars(cfg).items() if k != "git_config"}}
    log(f"results → {out}")

    results = []
    for name in cfg.systems.split(","):
        try:
            results.append(run_system(cfg, name, template, env))
        except Exception as e:  # keep going: one system failing is itself a result
            log(f"{name}: aborted: {e}")
            meta.setdefault("aborted", {})[name] = str(e)[:1000]
        with open(os.path.join(out, "results.json"), "w") as f:
            json.dump({"meta": meta, "results": results}, f, indent=2)
        if results:
            with open(os.path.join(out, "report.md"), "w") as f:
                f.write(render(cfg, meta, results))
    print(open(os.path.join(out, "report.md")).read() if results else "no results")
    ok = all(r["commits"]["complete"] and r["verify"]["lost_commits"] == 0 and
             r["fsck"]["corrupted_objects"] == 0 and r["restores"]["failed"] == 0
             for r in results if r["system"] == "clade")
    sys.exit(0 if ok and "aborted" not in meta else 1)


if __name__ == "__main__":
    main()
