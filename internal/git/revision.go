package git

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

type RevisionKind int

const (
	RevisionHead RevisionKind = iota + 1
	RevisionAncestor
	RevisionHex
	RevisionWorkspace
)

// Revision is syntax only; resolution must later enforce project reachability.
type Revision struct {
	Kind RevisionKind
	N    int
	Hex  string
}

var revisionHex = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
var ancestorCount = regexp.MustCompile(`^[1-9][0-9]{0,4}$`)

func ParseRevision(value string, allowWorkspace bool) (Revision, error) {
	switch {
	case value == "HEAD":
		return Revision{Kind: RevisionHead}, nil
	case value == "WORKSPACE" && allowWorkspace:
		return Revision{Kind: RevisionWorkspace}, nil
	case strings.HasPrefix(value, "HEAD~"):
		count := strings.TrimPrefix(value, "HEAD~")
		if ancestorCount.MatchString(count) {
			n, _ := strconv.Atoi(count) // At most five decimal digits.
			if n <= 10000 {
				return Revision{Kind: RevisionAncestor, N: n}, nil
			}
		}
	case revisionHex.MatchString(value):
		return Revision{Kind: RevisionHex, Hex: value}, nil
	}
	reason := "must be HEAD, HEAD~N (1–10000, no leading zeros), or 7–64 lowercase hex characters"
	hint := "Use HEAD, HEAD~N, or a SHA from clade log <project>."
	if allowWorkspace {
		reason += ", or WORKSPACE"
		hint += " WORKSPACE is also allowed here."
	}
	return Revision{}, &clierr.Error{
		Code: clierr.InvalidRevision, Message: fmt.Sprintf("revision %q: %s", value, reason),
		Hints: []string{hint},
	}
}
