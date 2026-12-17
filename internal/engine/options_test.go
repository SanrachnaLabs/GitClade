package engine

import (
	"strings"
	"testing"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
)

func TestParseActor(t *testing.T) {
	for _, value := range []string{"", "user:sahil", "agent:builder-7", "system:a._-9", "agent:" + strings.Repeat("a", 64)} {
		t.Run(value, func(t *testing.T) {
			actor, err := ParseActor(value)
			if err != nil || actor.String() != value {
				t.Fatalf("ParseActor(%q) = %v, %v", value, actor, err)
			}
		})
	}
	for _, value := range []string{"agent", "agent:", ":id", "robot:id", "Agent:id", "user:a:b", "user:a b", "user:a/b", "user:é", "user:a\n", "user:" + strings.Repeat("a", 65)} {
		t.Run(value, func(t *testing.T) {
			_, err := ParseActor(value)
			if err == nil || clierr.From(err).Code != clierr.InvalidArgument {
				t.Fatalf("ParseActor(%q) = %v", value, err)
			}
		})
	}
}

func TestSession(t *testing.T) {
	for _, value := range []string{"", "sess_123", strings.Repeat("x", 64)} {
		if err := ValidateSession(value); err != nil {
			t.Fatalf("valid session %q: %v", value, err)
		}
	}
	for _, value := range []string{"a:b", "a b", "a\n", "é", strings.Repeat("x", 65)} {
		if err := ValidateSession(value); err == nil {
			t.Fatalf("accepted invalid session %q", value)
		}
	}
}

func TestRequireActor(t *testing.T) {
	err := (Options{}).RequireActor()
	if err == nil || clierr.From(err).Code != clierr.ActorRequired {
		t.Fatalf("missing actor error = %v", err)
	}
	if !strings.Contains(strings.Join(clierr.From(err).HintTexts(), "\n"), "export CLADE_ACTOR=agent:<your-id>") {
		t.Fatal("missing actor hint")
	}
	if err := (Options{Actor: Actor{Kind: "agent", ID: "builder-7"}}).RequireActor(); err != nil {
		t.Fatal(err)
	}
	if err := (Options{Actor: Actor{Kind: "robot", ID: "id"}}).RequireActor(); err == nil {
		t.Fatal("accepted invalid constructed actor")
	}
}
