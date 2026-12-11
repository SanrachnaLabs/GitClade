package git

import (
	"bytes"
	"fmt"
	"strconv"
)

// IgnoreMatch is one verbose, NUL-delimited check-ignore record. An unmatched
// path has empty Source and Pattern and a zero Line.
type IgnoreMatch struct {
	Source  string
	Line    int
	Pattern string
	Path    string
}

func ParseCheckIgnore(data []byte) ([]IgnoreMatch, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != 0 {
		return nil, fmt.Errorf("check-ignore output is not NUL terminated")
	}
	fields := bytes.Split(data[:len(data)-1], []byte{0})
	if len(fields)%4 != 0 {
		return nil, fmt.Errorf("check-ignore output has %d fields, expected groups of four", len(fields))
	}
	matches := make([]IgnoreMatch, 0, len(fields)/4)
	for i := 0; i < len(fields); i += 4 {
		match := IgnoreMatch{Source: string(fields[i]), Pattern: string(fields[i+2]), Path: string(fields[i+3])}
		if match.Source != "" {
			line, err := strconv.Atoi(string(fields[i+1]))
			if err != nil || line < 1 || match.Pattern == "" {
				return nil, fmt.Errorf("check-ignore output has an invalid rule record")
			}
			match.Line = line
		} else if len(fields[i+1]) != 0 || match.Pattern != "" {
			return nil, fmt.Errorf("check-ignore output has an invalid unmatched record")
		}
		matches = append(matches, match)
	}
	return matches, nil
}
