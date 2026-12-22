package serveproto

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"testing"
)

// The header's length arrives before anything proves it, so reading must not
// set that much memory aside on the client's word.
func TestReadPushHeaderGrowsWithWhatArrives(t *testing.T) {
	var input bytes.Buffer
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], MaxHeader)
	input.Write(size[:])
	input.WriteString(`{"schema":1`)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := ReadPushHeader(&input)
	runtime.ReadMemStats(&after)
	if err == nil {
		t.Fatal("a cut-off header was accepted")
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<10 {
		t.Errorf("reading a header of 11 bytes allocated %d bytes", got)
	}
}
