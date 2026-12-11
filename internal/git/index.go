package git

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

type IndexEntry struct {
	Mode, SHA, Path string
	Size            int64
}

// IndexEntries gets modes, paths and exact stored blob sizes in one process.
// objectsize is available on the minimum Git version (2.45); unlike stat or
// cached index sizes, it measures the snapshot after attribute conversions.
func (e *Executor) IndexEntries(ctx context.Context) ([]IndexEntry, error) {
	out, err := e.Run(ctx, []string{"ls-files", "-z", "--format=%(objectmode) %(objectname) %(stage) %(objectsize)%x09%(path)"}, RunOptions{ReadOnly: true})
	if err != nil {
		return nil, Failure(err)
	}
	return ParseIndex(out)
}

func ParseIndex(data []byte) ([]IndexEntry, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != 0 {
		return nil, fmt.Errorf("index record missing NUL")
	}
	var entries []IndexEntry
	for _, record := range strings.Split(string(data[:len(data)-1]), "\x00") {
		header, path, ok := strings.Cut(record, "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 4 || fields[2] != "0" || path == "" {
			return nil, fmt.Errorf("invalid index record")
		}
		entry := IndexEntry{Mode: fields[0], SHA: fields[1], Path: path}
		if fields[3] == "-" && (entry.Mode == "160000" || entry.Mode == "040000") {
			entry.Size = -1 // Non-blobs are diagnosed by the staging validator.
		} else {
			var err error
			entry.Size, err = strconv.ParseInt(fields[3], 10, 64)
			if err != nil || entry.Size < 0 {
				return nil, fmt.Errorf("invalid index object size")
			}
		}
		entries = append(entries, entry)
	}
	return entries, nil
}
