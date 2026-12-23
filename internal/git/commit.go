package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type Commit struct {
	SHA                      string
	Parents                  []string
	Subject, Body            string
	Actor, Session, Op       string
	Author                   string
	Time                     time.Time
	RestoredFrom, ForkedFrom string
	Branch, MergedFrom       string
	// UpdatedFrom is Clade-Updated-From (<project>@<branch>@<sha>, ops update
	// and update-skip) and EmancipatedFrom is Clade-Emancipated-From
	// (<project>@<branch>, op emancipate). Roadmap specs 21 and 23 write them;
	// they are read from history already (spec 20).
	UpdatedFrom, EmancipatedFrom string
	Metadata                     map[string]string
}

const commitFormat = "format:%H%x00%P%x00%ct%x00%an%x00%B%x00"

func (e *Executor) ReadCommit(ctx context.Context, sha string) (Commit, error) {
	out, err := e.Run(ctx, []string{"log", "-1", "--no-show-signature", "--format=" + commitFormat, sha, "--"}, RunOptions{ReadOnly: true})
	if err != nil {
		return Commit{}, Failure(err)
	}
	commits, err := ParseCommits(out)
	if err != nil {
		return Commit{}, err
	}
	if len(commits) != 1 {
		return Commit{}, fmt.Errorf("expected one commit")
	}
	return commits[0], nil
}

// OriginCommit stops at the nearest create/fork on the first-parent chain,
// keeping a project's own origin distinct from its inherited fork history.
func (e *Executor) OriginCommit(ctx context.Context, head string) (Commit, error) {
	// git stops at the first message with such a line. Only if that line is not
	// the trailer (someone wrote it in a message) are the others read.
	for _, limit := range []string{"--max-count=1", "--max-count=-1"} {
		out, err := e.Run(ctx, []string{"log", "--first-parent", "--no-show-signature", "--format=" + commitFormat,
			"--extended-regexp", "--grep=^Clade-Op: (create|fork)$", limit, head, "--"}, RunOptions{ReadOnly: true})
		if err != nil {
			return Commit{}, Failure(err)
		}
		commits, err := ParseCommits(out)
		if err != nil {
			return Commit{}, err
		}
		for _, c := range commits {
			if c.Op == "create" || c.Op == "fork" {
				return c, nil
			}
		}
	}
	return Commit{}, nil
}

// ParseCommits consumes fixed NUL-delimited fields. Git separates log records
// with a newline, which is outside the message's NUL boundary.
func ParseCommits(data []byte) ([]Commit, error) {
	fields := strings.Split(string(data), "\x00")
	if len(fields) == 1 && fields[0] == "" {
		return nil, nil
	}
	if (len(fields)-1)%5 != 0 || strings.TrimSpace(fields[len(fields)-1]) != "" {
		return nil, fmt.Errorf("invalid commit record")
	}
	var commits []Commit
	for i := 0; i < len(fields)-1; i += 5 {
		seconds, err := strconv.ParseInt(fields[i+2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid commit timestamp: %w", err)
		}
		c := Commit{SHA: strings.TrimSpace(fields[i]), Parents: strings.Fields(fields[i+1]), Time: time.Unix(seconds, 0).UTC(), Author: fields[i+3], Metadata: map[string]string{}}
		message := strings.TrimRight(fields[i+4], "\n")
		if boundary := strings.LastIndex(message, "\n\n"); boundary >= 0 {
			block := strings.Split(message[boundary+2:], "\n")
			audit := len(block) > 0
			for _, line := range block {
				if !strings.HasPrefix(line, "Clade-") || !strings.Contains(line, ": ") {
					audit = false
				}
			}
			if audit {
				for _, line := range block {
					key, value, _ := strings.Cut(line, ": ")
					switch key {
					case "Clade-Actor":
						c.Actor = value
					case "Clade-Session":
						c.Session = value
					case "Clade-Op":
						c.Op = value
					case "Clade-Restored-From":
						c.RestoredFrom = value
					case "Clade-Forked-From":
						c.ForkedFrom = value
					case "Clade-Branch":
						c.Branch = value
					case "Clade-Merged-From":
						c.MergedFrom = value
					case "Clade-Updated-From":
						c.UpdatedFrom = value
					case "Clade-Emancipated-From":
						c.EmancipatedFrom = value
					default:
						if strings.HasPrefix(key, "Clade-Meta-") {
							c.Metadata[strings.TrimPrefix(key, "Clade-Meta-")] = value
						}
					}
				}
				message = message[:boundary]
			}
		}
		c.Subject, c.Body, _ = strings.Cut(message, "\n")
		c.Body = strings.TrimPrefix(c.Body, "\n")
		commits = append(commits, c)
	}
	return commits, nil
}

// History bounds the first-parent walk before decoding messages. Paths have
// literal semantics, including names containing git pathspec metacharacters.
func (e *Executor) History(ctx context.Context, start, path string, limit int) ([]Commit, error) {
	args := []string{"--literal-pathspecs", "log", "--first-parent", "--no-renames", "--no-show-signature", "--format=" + commitFormat, "--max-count=" + strconv.Itoa(limit), start, "--"}
	if path != "" {
		args = append(args, path)
	}
	out, err := e.Run(ctx, args, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	return ParseCommits(out)
}
