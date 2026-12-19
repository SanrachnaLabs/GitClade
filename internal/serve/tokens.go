// Package serve is clade serve (roadmap spec 31): the git-native view over
// HTTP(S). It adds the network, the tokens and their scope to the engine's own
// operations, and holds no state of its own beyond open connections.
package serve

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/engine"
	"github.com/SanrachnaLabs/GitClade/internal/lock"
)

// Token is one entry of .store/serve/tokens.json. Only the SHA-256 of the
// secret is stored: the secret itself is printed once, when it is made.
type Token struct {
	ID       string   `json:"id"`
	Actor    string   `json:"actor"`
	SHA256   string   `json:"sha256"`
	Projects []string `json:"projects"`
	Write    bool     `json:"write"`
	Expires  string   `json:"expires,omitempty"`

	hash    [sha256.Size]byte
	expires time.Time
}

// Expired reports whether the token is past its expiry at now.
func (t *Token) Expired(now time.Time) bool {
	return !t.expires.IsZero() && !now.Before(t.expires)
}

type tokenFile struct {
	Tokens []Token `json:"tokens"`
}

// TokenPath is the token file of a store.
func TokenPath(root string) string { return filepath.Join(root, ".store", "serve", "tokens.json") }

func tokenLockPath(root string) string {
	return filepath.Join(root, ".store", "locks", "_serve-tokens.lock")
}

var tokenID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// secretPrefix marks a token so a leaked one is easy to find and recognise.
const secretPrefix = "clade_"

func hashSecret(secret string) [sha256.Size]byte { return sha256.Sum256([]byte(secret)) }

func (t *Token) validate() error {
	if !tokenID.MatchString(t.ID) {
		return fmt.Errorf("token id %q must be 1–64 letters, digits, dots, underscores or hyphens", t.ID)
	}
	actor, err := engine.ParseActor(t.Actor)
	if err != nil || actor.String() == "" {
		return fmt.Errorf("token %s: actor %q must be kind:id", t.ID, t.Actor)
	}
	raw, err := hex.DecodeString(t.SHA256)
	if err != nil || len(raw) != sha256.Size {
		return fmt.Errorf("token %s: sha256 must be 64 hex characters", t.ID)
	}
	copy(t.hash[:], raw)
	if len(t.Projects) == 0 {
		return fmt.Errorf("token %s: projects must list at least one pattern", t.ID)
	}
	for _, pattern := range t.Projects {
		if strings.TrimSpace(pattern) == "" || strings.ContainsAny(pattern, "\x00\n") {
			return fmt.Errorf("token %s: invalid project pattern %q", t.ID, pattern)
		}
	}
	t.expires = time.Time{}
	if t.Expires != "" {
		when, err := time.Parse(time.RFC3339, t.Expires)
		if err != nil {
			return fmt.Errorf("token %s: expires %q is not an RFC 3339 time", t.ID, t.Expires)
		}
		t.expires = when
	}
	return nil
}

// ParseTokens reads and checks the contents of a token file.
func ParseTokens(data []byte) ([]Token, error) {
	var file tokenFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("invalid JSON: %w", err)
	}
	seen := map[string]bool{}
	for i := range file.Tokens {
		if err := file.Tokens[i].validate(); err != nil {
			return nil, err
		}
		if seen[file.Tokens[i].ID] {
			return nil, fmt.Errorf("token id %q appears twice", file.Tokens[i].ID)
		}
		seen[file.Tokens[i].ID] = true
	}
	return file.Tokens, nil
}

// TokenFile reads .store/serve/tokens.json for the server. The file is read
// again whenever it changes, so removing a token takes effect on the next
// request. A missing file is an empty list; a broken one fails closed.
type TokenFile struct {
	path string

	mu     sync.Mutex
	tokens []Token
	err    error
	// Identity of the file as last read.
	stat    fileStamp
	readAt  time.Time
	present bool
}

type fileStamp struct {
	size    int64
	modTime time.Time
	inode   uint64
}

// NewTokenFile opens the token file of a store; it fails when the file is
// there and invalid.
func NewTokenFile(root string) (*TokenFile, error) {
	f := &TokenFile{path: TokenPath(root)}
	if _, err := f.current(); err != nil {
		return nil, err
	}
	return f, nil
}

// Count is the number of tokens now in the file.
func (f *TokenFile) Count() int {
	tokens, _ := f.current()
	return len(tokens)
}

// racyWindow is how long after its modification time a file is read again on
// every request: a rewrite within the clock's granularity can leave the same
// stamp (git's "racy" index entries).
const racyWindow = 2 * time.Second

func (f *TokenFile) current() ([]Token, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info, err := os.Stat(f.path)
	if errors.Is(err, os.ErrNotExist) {
		f.tokens, f.err, f.present, f.stat = nil, nil, false, fileStamp{}
		return nil, nil
	}
	if err != nil {
		f.tokens, f.err = nil, err
		return nil, err
	}
	stamp := fileStamp{size: info.Size(), modTime: info.ModTime(), inode: inode(info)}
	if f.present && stamp == f.stat && f.readAt.Sub(stamp.modTime) > racyWindow {
		return f.tokens, f.err
	}
	data, err := os.ReadFile(f.path)
	f.present, f.stat, f.readAt = true, stamp, time.Now()
	if err != nil {
		f.tokens, f.err = nil, err
		return nil, err
	}
	tokens, err := ParseTokens(data)
	if err != nil {
		f.tokens, f.err = nil, fmt.Errorf("%s: %w", f.path, err)
		return nil, f.err
	}
	f.tokens, f.err = tokens, nil
	return tokens, nil
}

// Lookup finds the token a bearer secret belongs to. Every stored hash is
// compared, in constant time, whatever the answer. An unknown, expired or
// malformed secret gives nil and no reason.
func (f *TokenFile) Lookup(secret string, now time.Time) (*Token, error) {
	tokens, err := f.current()
	if err != nil {
		return nil, err
	}
	sum := hashSecret(secret)
	var found *Token
	for i := range tokens {
		if subtle.ConstantTimeCompare(sum[:], tokens[i].hash[:]) == 1 {
			t := tokens[i]
			found = &t
		}
	}
	if found == nil || found.Expired(now) {
		return nil, nil
	}
	return found, nil
}

// TokenOptions are the settings of a new token.
type TokenOptions struct {
	ID       string
	Actor    engine.Actor
	Projects []string
	ReadOnly bool
	Expires  time.Time
}

// AddToken makes a token, stores its hash, and returns the secret: the only
// time it exists outside the client that got it.
func AddToken(ctx context.Context, root string, opts TokenOptions, timeout time.Duration) (secret string, token Token, err error) {
	if !tokenID.MatchString(opts.ID) {
		return "", Token{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "a token id is 1–64 letters, digits, dots, underscores or hyphens"}
	}
	if opts.Actor.String() == "" {
		return "", Token{}, &clierr.Error{Code: clierr.ActorRequired, Message: "a token needs the actor it acts as",
			Hints: []clierr.Hint{clierr.Say("Pass --actor agent:<id>; every push made with the token is recorded as it.")}}
	}
	if len(opts.Projects) == 0 {
		return "", Token{}, &clierr.Error{Code: clierr.InvalidArgument, Message: "a token needs at least one --project pattern",
			Hints: []clierr.Hint{clierr.Say("Patterns use gitignore syntax: --project 'apps/sales-*'. A token sees no other project.")}}
	}
	for _, pattern := range opts.Projects {
		if strings.TrimSpace(pattern) == "" || strings.ContainsAny(pattern, "\x00\n") {
			return "", Token{}, &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("invalid --project pattern %q", pattern)}
		}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", Token{}, &clierr.Error{Code: clierr.Internal, Message: "could not read random bytes", Cause: err}
	}
	secret = secretPrefix + base64.RawURLEncoding.EncodeToString(raw)
	sum := hashSecret(secret)
	token = Token{ID: opts.ID, Actor: opts.Actor.String(), SHA256: hex.EncodeToString(sum[:]), Projects: opts.Projects, Write: !opts.ReadOnly}
	if !opts.Expires.IsZero() {
		token.Expires = opts.Expires.UTC().Format(time.RFC3339)
	}
	err = editTokens(ctx, root, timeout, func(tokens []Token) ([]Token, error) {
		for _, existing := range tokens {
			if existing.ID == token.ID {
				return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "a token with id " + token.ID + " exists already",
					Hints: []clierr.Hint{clierr.Say("Pick another id, or remove the old token first: clade serve token remove " + token.ID)}}
			}
		}
		return append(tokens, token), nil
	})
	if err != nil {
		return "", Token{}, err
	}
	return secret, token, nil
}

// RemoveToken deletes a token; the server stops accepting it at its next request.
func RemoveToken(ctx context.Context, root, id string, timeout time.Duration) error {
	return editTokens(ctx, root, timeout, func(tokens []Token) ([]Token, error) {
		for i, token := range tokens {
			if token.ID == id {
				return append(tokens[:i:i], tokens[i+1:]...), nil
			}
		}
		return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "there is no token with id " + id,
			Hints: []clierr.Hint{clierr.Command("see them: ", "serve", "token", "list")}}
	})
}

// ListTokens returns the tokens of a store, sorted by id.
func ListTokens(root string) ([]Token, error) {
	data, err := os.ReadFile(TokenPath(root))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &clierr.Error{Code: clierr.Internal, Message: "could not read " + TokenPath(root), Cause: err}
	}
	tokens, err := ParseTokens(data)
	if err != nil {
		return nil, &clierr.Error{Code: clierr.InvalidArgument, Message: "the token file is invalid: " + err.Error(),
			Hints: []clierr.Hint{clierr.Say("Fix or remove " + TokenPath(root) + ".")}}
	}
	sort.Slice(tokens, func(i, j int) bool { return tokens[i].ID < tokens[j].ID })
	return tokens, nil
}

// editTokens changes the token file under a lock of its own: the new content
// is written to a file of mode 0600 next to it and renamed over it, so a
// running server never reads half a file.
func editTokens(ctx context.Context, root string, timeout time.Duration, edit func([]Token) ([]Token, error)) error {
	l, err := lock.Acquire(ctx, tokenLockPath(root), lock.Exclusive, timeout)
	if err != nil {
		return err
	}
	defer l.Release()
	tokens, err := ListTokens(root)
	if err != nil {
		return err
	}
	tokens, err = edit(tokens)
	if err != nil {
		return err
	}
	dir := filepath.Dir(TokenPath(root))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return &clierr.Error{Code: clierr.Internal, Message: "could not create " + dir, Cause: err}
	}
	if tokens == nil {
		tokens = []Token{}
	}
	data, err := json.MarshalIndent(tokenFile{Tokens: tokens}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tokens-*")
	if err != nil {
		return &clierr.Error{Code: clierr.Internal, Message: "could not write the token file", Cause: err}
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(append(data, '\n'))
		if err == nil {
			err = tmp.Sync()
		}
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), TokenPath(root))
	}
	if err != nil {
		return &clierr.Error{Code: clierr.Internal, Message: "could not write the token file", Cause: err}
	}
	return nil
}

// ParseExpiry reads --expires: an RFC 3339 time, a date (midnight UTC), or a
// span from now such as 30d or 36h.
func ParseExpiry(value string, now time.Time) (time.Time, error) {
	bad := &clierr.Error{Code: clierr.InvalidArgument, Message: fmt.Sprintf("invalid --expires %q", value),
		Hints: []clierr.Hint{clierr.Say("Use a time like 2027-03-01T00:00:00Z, a date like 2027-03-01, or a span like 30d or 12h.")}}
	if when, err := time.Parse(time.RFC3339, value); err == nil {
		return when, nil
	}
	if when, err := time.Parse("2006-01-02", value); err == nil {
		return when, nil
	}
	if days, ok := strings.CutSuffix(value, "d"); ok {
		var n int
		if _, err := fmt.Sscanf(days, "%d", &n); err == nil && n > 0 && fmt.Sprint(n) == days {
			return now.AddDate(0, 0, n), nil
		}
		return time.Time{}, bad
	}
	if span, err := time.ParseDuration(value); err == nil && span > 0 {
		return now.Add(span), nil
	}
	return time.Time{}, bad
}
