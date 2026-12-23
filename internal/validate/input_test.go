package validate

import (
	"fmt"
	"math/rand"
	"os/exec"
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func assertValidation(t *testing.T, err error, valid bool, code clierr.Code, field string) {
	t.Helper()
	if valid {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	if err == nil {
		t.Fatal("invalid value accepted")
	}
	e := clierr.From(err)
	if e.Code != code || !strings.Contains(e.Message, field) || len(e.Details) != 0 || len(e.Hints) == 0 {
		t.Fatalf("incomplete validation error: %+v", e)
	}
}

func TestProjectID(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		valid       bool
	}{
		{"letter", "a", true}, {"digit", "7", true}, {"hyphens", "apps/my--app-2", true},
		{"63 chars", strings.Repeat("a", 63), true}, {"64 chars", strings.Repeat("a", 64), false},
		{"8 segments", strings.TrimSuffix(strings.Repeat("a/", 8), "/"), true},
		{"9 segments", strings.TrimSuffix(strings.Repeat("a/", 9), "/"), false},
		{"255 bytes", strings.Join([]string{strings.Repeat("a", 63), strings.Repeat("a", 63), strings.Repeat("a", 63), strings.Repeat("a", 63)}, "/"), true},
		{"256 bytes", strings.Join([]string{strings.Repeat("a", 63), strings.Repeat("a", 63), strings.Repeat("a", 63), strings.Repeat("a", 62), "a"}, "/"), false},
		{"empty", "", false}, {"leading slash", "/a", false}, {"trailing slash", "a/", false},
		{"double slash", "a//b", false}, {"uppercase", "A", false}, {"unicode", "é", false},
		{"leading hyphen", "-x", false}, {"trailing hyphen", "x-", false}, {"hyphen only", "-", false},
		{"dot", "a/./b", false}, {"parent", "../x", false}, {"store", ".store/x", false},
		{"git", ".git", false}, {"reserved", "a/_b/c", false}, {"underscore", "node_modules/x", false},
		{"whitespace", " a", false}, {"newline", "a\nb", false}, {"tab", "a\tb", false},
		{"backslash", "a\\b", false}, {"NUL", "a\x00b", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertValidation(t, ProjectID(tc.value), tc.valid, clierr.InvalidProjectID, "project ID")
		})
	}
}

// branchNames of exactly 200 bytes: one part, and as many parts as fit.
var (
	longestPart  = strings.Repeat("a", 200)
	longestParts = "aa/" + strings.Repeat("a/", 98) + "a"
)

func TestBranchName(t *testing.T) {
	if len(longestPart) != 200 || len(longestParts) != 200 {
		t.Fatal("bad boundary fixtures")
	}
	for _, valid := range []string{
		"main", "region-filter", "a", "agent/run-12", "a/b/c/d/e/f", "x1/" + strings.Repeat("a", 64),
		"release/v1.2", "Release/v1.2_x-y", "Feature_x", "fix/a_b", "Main", "v1.0.0", "a-", "a/-b", "a./b",
		"_b", "_b/x", "x/_b/main", "__", "123", "issue/123", "abc1234", "WORKSPACE", "refs/x",
		"a.index/b", "a.json/b", "x.lockfile", "x.lock-1", "x/HEAD", "HEADS", "head-x",
		longestPart, longestParts,
	} {
		if err := BranchName(valid); err != nil {
			t.Errorf("%q rejected: %v", valid, err)
		}
	}
	for _, invalid := range []string{
		"", "/a", "a/", "a//b", "-", "-a", "--confirm", "-a/b",
		"a b", "a\tb", "a\n", "a\x00", "a~1", "a^", "a:b", "a?", "a*", "a[0]", "a\\b",
		"a@b", "@", "a@{1}", "é", "café", "a+b", "a,b", "a#1", "a=b", "a;b", "a&b", "a$b", "a%2F", "a(b)", "a{b}", "a'b", "a\"b", "a!b", "a|b", "a<b>",
		".", "..", "a..b", ".a", "a/.b", "a.", "a/b.",
		"a.lock", "a/b.lock/c", "a.LOCK", "a.Lock/b",
		"HEAD", "head", "Head", "HEAD/x", "head/x",
		longestPart + "a", longestParts + "a",
	} {
		err := BranchName(invalid)
		if err == nil || clierr.From(err).Code != clierr.InvalidBranchName {
			t.Errorf("%q: %v", invalid, err)
		}
	}
}

// Whatever BranchName accepts, git must accept as a ref, on its own and inside
// a project's and a deleted branch's ref.
func TestBranchNameAgreesWithGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	rng := rand.New(rand.NewSource(7))
	pieces := []string{"a", "Z", "0", "-", "_", ".", "..", "/", "lock", ".lock", "@", "HEAD", "_b", "123", " ", "~", "é"}
	accepted := 0
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for n := rng.Intn(6) + 1; n > 0; n-- {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		name := b.String()
		if BranchName(name) != nil {
			continue
		}
		accepted++
		for _, ref := range []string{"refs/heads/" + name, "refs/heads/projects/apps/x/_b/" + name, "refs/clade/deleted/apps/x/_b/" + name + "/1"} {
			if out, err := exec.Command("git", "check-ref-format", ref).CombinedOutput(); err != nil {
				t.Fatalf("git refuses %q: %v %s", ref, err, out)
			}
		}
		if accepted >= 300 {
			break
		}
	}
	if accepted < 100 {
		t.Fatalf("only %d random names were accepted", accepted)
	}
}

func TestWorkspacePath(t *testing.T) {
	longPath := strings.Repeat(strings.Repeat("a", 255)+"/", 15) + strings.Repeat("a", 254) + "/a"
	if len(longPath) != 4096 {
		t.Fatal("bad boundary fixture")
	}
	for _, tc := range []struct {
		name, value      string
		allowRoot, valid bool
	}{
		{"file", "src/app.tsx", false, true}, {"unicode", "源/é.txt", false, true},
		{"spaces", "my files/a b", false, true}, {"option-like path", "--output=x", false, true},
		{"root allowed", "", true, true}, {"root disallowed", "", false, false},
		{"255 byte segment", strings.Repeat("a", 255), false, true},
		{"256 byte segment", strings.Repeat("a", 256), false, false},
		{"unicode byte limit", strings.Repeat("é", 128), false, false},
		{"4096 bytes", longPath, false, true}, {"4097 bytes", longPath + "b", false, false},
		{"absolute", "/etc/passwd", true, false}, {"dot prefix", "./src", true, false},
		{"trailing slash", "src/", true, false}, {"empty segment", "a//b", true, false},
		{"dot", ".", true, false}, {"dot inside", "a/./b", false, false},
		{"parent", "..", true, false}, {"parent inside", "a/../../b", false, false},
		{"NUL", "a\x00b", false, false}, {"backslash", "a\\b", false, false},
		{"newline", "a\nb", false, false}, {"tab", "a\tb", false, false},
		{"git", ".git/config", false, false}, {"git case", "a/.GiT/config", false, false},
		{"git suffix", "a/.git", false, false}, {"git-like", "a/.github/config", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertValidation(t, WorkspacePath(tc.value, tc.allowRoot), tc.valid, clierr.InvalidPath, "path")
		})
	}
}

func TestCommitMessage(t *testing.T) {
	for _, tc := range []struct {
		name, value, want string
		valid             bool
	}{
		{"one byte", "a", "a", true}, {"trim", "  subject\n\nbody \t\n\u2003", "  subject\n\nbody", true},
		{"long subject", strings.Repeat("é", 5000), strings.Repeat("é", 5000), true},
		{"16 KiB", "s\n" + strings.Repeat("a", 16382), "s\n" + strings.Repeat("a", 16382), true},
		{"over 16 KiB", "s\n" + strings.Repeat("a", 16383), "", false},
		{"oversize before trim", "s" + strings.Repeat(" ", 16384), "", false},
		{"empty", "", "", false}, {"whitespace", " \t\n", "", false},
		{"empty first line", "\nbody", "", false}, {"blank first line", " \t\nbody", "", false},
		{"invalid UTF8", string([]byte{255}), "", false}, {"NUL", "s\x00", "", false},
		{"trailer", "Subject\n\nClade-Actor: agent:fake", "", false},
		{"trailer case", "s\ncLaDe-MeTa-Key: x", "", false},
		{"trailer hyphens", "s\nClade---: x", "", false},
		{"subject trailer", "Clade-Op: create", "", false},
		{"ordinary body", "s\nDiscuss Clade-Actor: usage", "s\nDiscuss Clade-Actor: usage", true},
		{"trailer digits", "s\nClade-X1: x", "", false},
		{"metadata trailer", "s\n\nClade-Meta-ticket1: spoofed", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CommitMessage(tc.value)
			assertValidation(t, err, tc.valid, clierr.InvalidArgument, "message (-m)")
			if got != tc.want {
				t.Fatalf("message = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMetadata(t *testing.T) {
	entries := func(n int) []string {
		values := make([]string, n)
		for i := range values {
			values[i] = fmt.Sprintf("Key-%d=value", i)
		}
		return values
	}
	for _, tc := range []struct {
		name   string
		values []string
		valid  bool
	}{
		{"none", nil, true}, {"normal", []string{"Ticket-1=x", "empty=", "equals=a=b", "utf8=é", "tab=a\tb"}, true},
		{"32 entries", entries(32), true}, {"33 entries", entries(33), false},
		{"64 char key", []string{strings.Repeat("a", 64) + "=x"}, true},
		{"65 char key", []string{strings.Repeat("a", 65) + "=x"}, false},
		{"1 KiB", []string{"a=" + strings.Repeat("é", 512)}, true},
		{"over 1 KiB", []string{"a=" + strings.Repeat("é", 512) + "x"}, false},
		{"no equals", []string{"a"}, false}, {"empty key", []string{"=a"}, false},
		{"numeric first", []string{"1a=x"}, false}, {"hyphen first", []string{"-a=x"}, false},
		{"underscore", []string{"a_b=x"}, false}, {"unicode key", []string{"é=x"}, false},
		{"key space", []string{" a=x"}, false}, {"duplicate", []string{"a=x", "a=y"}, false},
		{"case distinct", []string{"A=x", "a=y"}, true},
		{"newline", []string{"a=x\ny"}, false}, {"CR", []string{"a=x\ry"}, false},
		{"NUL", []string{"a=x\x00y"}, false}, {"invalid UTF8", []string{"a=" + string([]byte{255})}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseMetadata(tc.values)
			assertValidation(t, err, tc.valid, clierr.InvalidArgument, "metadata (--meta")
			if tc.valid {
				if len(got) != len(tc.values) {
					t.Fatal("entries lost")
				}
				for i, entry := range got {
					if entry.Key+"="+entry.Value != tc.values[i] {
						t.Fatal("metadata normalized")
					}
				}
			}
		})
	}
	assertValidation(t, Metadata([]MetadataEntry{{Key: "a", Value: "x\ny"}}), false, clierr.InvalidArgument, "metadata")
}

func TestRemoteBranchName(t *testing.T) {
	for _, valid := range []string{"main", "Main", "release/v1.2", "feature/x-y_z", "a", "v1.2.3", "user/Name/topic", "fix#12", "a.b", "é-branch", "heads/x", "x.lockfile", "a@b", strings.Repeat("a", 255), strings.Repeat("branch/", 40) + "final"} {
		if err := RemoteBranchName(valid); err != nil {
			t.Errorf("%q rejected: %v", valid, err)
		}
	}
	for _, tc := range []struct{ value, why string }{
		{"", "empty"}, {"-delete", "leading dash"}, {"--upload-pack=x", "option"}, {"-", "dash"},
		{"HEAD", "HEAD"}, {"@", "at"}, {"refs/heads/main", "full refname"}, {"refs/tags/v1", "full refname"},
		{"a..b", "dots"}, {"../../etc", "dots"}, {"a@{1}", "reflog form"}, {"a@{-1}", "reflog form"}, {"main:other", "colon"},
		{"a b", "space"}, {"a\tb", "tab"}, {"a\nb", "newline"}, {"a\x00b", "NUL"}, {"a\x7fb", "DEL"}, {"a\x1bb", "ESC"},
		{"a~1", "tilde"}, {"a^", "caret"}, {"a?", "question"}, {"a*", "star"}, {"a[b]", "bracket"}, {"a\\b", "backslash"},
		{"a/", "trailing slash"}, {"/a", "leading slash"}, {"a//b", "empty component"}, {"a.", "trailing dot"},
		{"a/.hidden", "component starts with dot"}, {".x", "starts with dot"}, {"a.lock", "lock"}, {"a/b.lock/c", "lock component"},
		{"a/b.lock", "lock suffix"}, {"\xff\xfe", "not UTF-8"}, {"a\u0085b", "Unicode control"},
	} {
		err := RemoteBranchName(tc.value)
		if err == nil {
			t.Errorf("%q (%s) accepted", tc.value, tc.why)
			continue
		}
		if e := clierr.From(err); e.Code != clierr.InvalidBranchName || len(e.Hints) != 1 || !strings.Contains(e.Hints[0].Text, "release/v1.2") {
			t.Errorf("%q: error = %+v", tc.value, e)
		}
	}
}

// Whatever RemoteBranchName accepts, git must accept as refs/heads/<name>, and
// it must not parse as an option. A random corpus built from the troublesome
// characters checks this against the real git.
func TestRemoteBranchNameAgreesWithGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	rng := rand.New(rand.NewSource(11))
	pieces := []string{"a", "b", "Z", "0", "-", "_", ".", "..", "/", "//", "@", "@{", "{", "}", "lock", ".lock", "~", "^", ":", "?", "*", "[", "\\", " ", "\t", "refs", "HEAD", "é"}
	accepted := 0
	for i := 0; i < 3000; i++ {
		var b strings.Builder
		for n := rng.Intn(6) + 1; n > 0; n-- {
			b.WriteString(pieces[rng.Intn(len(pieces))])
		}
		name := b.String()
		if RemoteBranchName(name) != nil {
			continue
		}
		accepted++
		if strings.HasPrefix(name, "-") {
			t.Fatalf("%q accepted with a leading dash", name)
		}
		if out, err := exec.Command("git", "check-ref-format", "refs/heads/"+name).CombinedOutput(); err != nil {
			t.Fatalf("%q accepted, but git refuses it: %v %s", name, err, out)
		}
	}
	if accepted < 100 {
		t.Fatalf("only %d of the random names were accepted; the corpus is too hostile to test anything", accepted)
	}
}
