package main

import (
	"runtime/debug"
	"strings"
)

// Release builds set these with -ldflags "-X main.version=... -X main.commit=...
// -X main.date=...". Builds from go install or go build leave them empty and
// fall back to what the Go toolchain records.
var (
	version string
	commit  string
	date    string
)

func versionLine() string {
	v, c, d := version, commit, date
	if info, ok := debug.ReadBuildInfo(); ok {
		if v == "" && info.Main.Version != "(devel)" {
			v = info.Main.Version
		}
		for _, setting := range info.Settings {
			switch {
			case setting.Key == "vcs.revision" && c == "":
				c = setting.Value
			case setting.Key == "vcs.time" && d == "":
				d = setting.Value
			}
		}
	}
	return formatVersion(v, c, d)
}

// formatVersion prints "clade 0.1.0 (commit abc1234, built 2026-12-12)",
// leaving out whatever the build did not record.
func formatVersion(v, c, d string) string {
	v = strings.TrimPrefix(v, "v")
	if v == "" {
		v = "dev"
	}
	var details []string
	if c != "" {
		if len(c) > 7 {
			c = c[:7]
		}
		details = append(details, "commit "+c)
	}
	if d != "" {
		if len(d) > 10 {
			d = d[:10]
		}
		details = append(details, "built "+d)
	}
	line := "clade " + v
	if len(details) > 0 {
		line += " (" + strings.Join(details, ", ") + ")"
	}
	return line
}
