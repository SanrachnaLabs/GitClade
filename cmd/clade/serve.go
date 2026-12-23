package main

import (
	"context"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/SanrachnaLabs/GitClade/internal/clierr"
	"github.com/SanrachnaLabs/GitClade/internal/serve"
)

type tokenJSON struct {
	Schema   int      `json:"schema"`
	ID       string   `json:"id"`
	Actor    string   `json:"actor"`
	Projects []string `json:"projects"`
	Write    bool     `json:"write"`
	Expires  string   `json:"expires,omitempty"`
	Expired  bool     `json:"expired,omitempty"`
	// Token is the secret, in the answer of add only.
	Token string `json:"token,omitempty"`
}

type tokenRemovedJSON struct {
	Schema  int    `json:"schema"`
	ID      string `json:"id"`
	Removed bool   `json:"removed"`
}

func clockOf(inv invocation) time.Time {
	if inv.options.Now != nil {
		return inv.options.Now()
	}
	return time.Now()
}

func runServe(ctx context.Context, inv invocation) error {
	v := inv.flags
	maxBody, err := serve.ParseSize(v.maxBody)
	if err != nil {
		return err
	}
	if v.maxConcurrent < 1 {
		return clierr.Usage("--max-concurrent must be at least 1")
	}
	if v.requestTimeout <= 0 {
		return clierr.Usage("--request-timeout must be more than 0, such as 90m or 2h")
	}
	tokens, err := serve.NewTokenFile(inv.store.Root)
	if err != nil {
		return &clierr.Error{Code: clierr.InvalidArgument, Message: "the token file is invalid: " + err.Error(), Cause: err,
			Hints: []clierr.Hint{clierr.Say("Fix or remove " + serve.TokenPath(inv.store.Root) + ".")}}
	}
	// Like the token file: a broken one is better found now than at a push.
	if _, err := inv.store.Config(ctx); err != nil {
		return err
	}
	server, err := serve.New(serve.Config{
		Store: inv.store, Tokens: tokens, Listen: v.listen, TLSCert: v.tlsCert, TLSKey: v.tlsKey,
		MaxBody: maxBody, MaxConcurrent: v.maxConcurrent, Timeout: v.requestTimeout, LockTimeout: inv.options.LockTimeout,
		Log: inv.output.stderr, Now: inv.options.Now, AutoMaintain: inv.getenv("CLADE_AUTO_MAINTAIN") != "0",
	})
	if err != nil {
		return err
	}
	if warning := serve.WarnTokenFileMode(inv.store.Root); warning != "" {
		inv.output.Note("%s", warning)
	}
	if tokens.Count() == 0 {
		inv.output.Note("no tokens yet: every request is refused until you run clade serve token add")
	}
	ln, err := server.Listen()
	if err != nil {
		return err
	}
	return server.Serve(ctx, ln)
}

func tokenView(t serve.Token, now time.Time) tokenJSON {
	return tokenJSON{Schema: schemaVersion, ID: t.ID, Actor: t.Actor, Projects: t.Projects, Write: t.Write, Expires: t.Expires, Expired: t.Expired(now)}
}

func runTokenAdd(ctx context.Context, inv invocation) error {
	v := inv.flags
	opts := serve.TokenOptions{ID: inv.args[0], Actor: inv.options.Actor, Projects: v.projects, ReadOnly: v.readOnly}
	if v.expires != "" {
		when, err := serve.ParseExpiry(v.expires, clockOf(inv))
		if err != nil {
			return err
		}
		opts.Expires = when
	}
	secret, token, err := serve.AddToken(ctx, inv.store.Root, opts, inv.options.LockTimeout)
	if err != nil {
		return err
	}
	if inv.output.json {
		view := tokenView(token, clockOf(inv))
		view.Token = secret
		return inv.output.JSON(view)
	}
	inv.output.Result("%s\n", secret)
	access := "read and write"
	if !token.Write {
		access = "read only"
	}
	inv.output.Note("token %s acts as %s on %s (%s); it is not shown again: keep it in CLADE_TOKEN", token.ID, token.Actor, strings.Join(token.Projects, ", "), access)
	return nil
}

func runTokenList(_ context.Context, inv invocation) error {
	tokens, err := serve.ListTokens(inv.store.Root)
	if err != nil {
		return err
	}
	now := clockOf(inv)
	if inv.output.json {
		for _, t := range tokens {
			if err := inv.output.JSON(tokenView(t, now)); err != nil {
				return err
			}
		}
		return nil
	}
	if len(tokens) == 0 {
		inv.output.Note("no tokens; issue one with clade serve token add")
		return nil
	}
	w := tabwriter.NewWriter(inv.output.stdout, 0, 0, 2, ' ', 0)
	w.Write([]byte("ID\tACTOR\tACCESS\tEXPIRES\tPROJECTS\n"))
	for _, t := range tokens {
		access, expires := "read-write", "never"
		if !t.Write {
			access = "read-only"
		}
		if t.Expires != "" {
			expires = t.Expires
			if t.Expired(now) {
				expires += " (expired)"
			}
		}
		w.Write([]byte(t.ID + "\t" + t.Actor + "\t" + access + "\t" + expires + "\t" + strings.Join(t.Projects, " ") + "\n"))
	}
	return w.Flush()
}

func runTokenRemove(ctx context.Context, inv invocation) error {
	if err := serve.RemoveToken(ctx, inv.store.Root, inv.args[0], inv.options.LockTimeout); err != nil {
		return err
	}
	if inv.output.json {
		return inv.output.JSON(tokenRemovedJSON{Schema: schemaVersion, ID: inv.args[0], Removed: true})
	}
	inv.output.Result("removed token %s\n", inv.args[0])
	return nil
}
