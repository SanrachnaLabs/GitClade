package main

import (
	"context"
	"flag"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestHelpFlagsMatchParser(t *testing.T) {
	// Parse the advertised flag declarations, including aliases, independently
	// of the formatter. Comparing both ways catches missing and invented flags.
	declaration := regexp.MustCompile(`(?m)^  (-{1,2}[a-z][a-z-]*)(?:, (--[a-z][a-z-]*))?`)
	a := newApp(nil, nil, func(string) string { return "" })
	globals, _ := a.globals()
	for _, cmd := range append([]*command{nil}, commandTable()...) {
		name, args := "general", []string{"help"}
		want := map[string]bool{}
		globals.VisitAll(func(f *flag.Flag) { want[f.Name] = true })
		if cmd != nil {
			name, args = cmd.name, []string{"help", cmd.name}
			cmd.flags.VisitAll(func(f *flag.Flag) { want[f.Name] = true })
		}
		t.Run(name, func(t *testing.T) {
			code, text, stderr := runCLI(context.Background(), args, nil)
			if code != 0 || stderr != "" {
				t.Fatalf("help: %d %s", code, stderr)
			}
			got := map[string]bool{}
			for _, match := range declaration.FindAllStringSubmatch(text, -1) {
				for _, token := range match[1:] {
					if token != "" {
						got[strings.TrimLeft(token, "-")] = true
					}
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("advertised flags %v; parser flags %v", got, want)
			}
			// Exercise each registered flag through the actual parser, stopping
			// at help so values do not need a store or command-specific validation.
			var names []string
			for flagName := range want {
				names = append(names, flagName)
			}
			sort.Strings(names)
			for _, flagName := range names {
				f := globals.Lookup(flagName)
				if cmd != nil && cmd.flags.Lookup(flagName) != nil {
					f = cmd.flags.Lookup(flagName)
				}
				value := f.DefValue
				if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
					value = "true"
				}
				parseArgs := []string{"--" + flagName + "=" + value, "--help"}
				if cmd != nil {
					parseArgs = append([]string{cmd.name}, parseArgs...)
				}
				if code, _, errText := runCLI(context.Background(), parseArgs, nil); code != 0 {
					t.Fatalf("flag %s: %d %s", flagName, code, errText)
				}
			}
		})
	}
}
