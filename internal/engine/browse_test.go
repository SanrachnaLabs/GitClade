package engine

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/SanrachnaLabs/GitClade/internal/git"
)

// plumbingFile makes content the one file, "f", of a new project, with plain
// git: it takes a file of any size.
func plumbingFile(t *testing.T, s *Store, project string, content []byte) {
	t.Helper()
	ctx := context.Background()
	p := createProject(t, s, project, nil)
	run := func(stdin []byte, identity *git.CommitIdentity, args ...string) string {
		t.Helper()
		out, err := s.Executor().Run(ctx, args, git.RunOptions{Stdin: bytes.NewReader(stdin), Identity: identity})
		if err != nil {
			t.Fatal(git.Failure(err))
		}
		return strings.TrimSpace(string(out))
	}
	blob := run(content, nil, "hash-object", "-w", "--stdin")
	tree := run([]byte("100644 blob "+blob+"\tf\n"), nil, "mktree")
	who := &git.CommitIdentity{AuthorName: "t", AuthorEmail: "t@t", CommitterName: "t", CommitterEmail: "t@t", Time: projectOptions().Now()}
	commit := run(nil, who, "commit-tree", tree, "-p", p.Head, "-m", "f")
	run(nil, nil, "update-ref", s.BranchRef(project, MainBranch), commit)
}

// catWhole is cat over a file held in memory whole: the plain way, to compare
// the streaming one with. It finds the characters of a text file by decoding it
// from its start, a byte that is not UTF-8 counting as one. badOffset is the
// refusal of an offset.
func catWhole(data []byte, input CatOptions) (want CatResult, badOffset bool) {
	size := int64(len(data))
	binary := binaryStart(data)
	want = CatResult{Size: size, BinaryNotice: binary && !input.Binary}
	if want.BinaryNotice {
		return want, false
	}
	boundary := make([]bool, size+1)
	for pos := 0; pos < len(data); {
		boundary[pos] = true
		_, n := utf8.DecodeRune(data[pos:])
		pos += n
	}
	boundary[size] = true
	if !binary && !boundary[input.Offset] {
		return CatResult{}, true
	}
	end := min(input.Offset+input.MaxBytes, size)
	if !binary {
		for !boundary[end] {
			end--
		}
		if end == input.Offset && end < size {
			for end++; !boundary[end]; end++ {
			}
		}
	}
	want.Data, want.End, want.Truncated = data[input.Offset:end], end, end < size
	return want, false
}

// catSamples are files of every kind cat tells apart, some long enough to
// cross the 8192 bytes that decide between text and binary.
func catSamples() map[string][]byte {
	mixed := strings.Repeat("aé€𝄞\n", 6)
	long := strings.Repeat("a", 8188) + "𝄞€é日" + strings.Repeat("b€", 40)
	// Invalid bytes past the probe leave a file text.
	tail := "x\x80\x80\x80\x80\x80\x80y\xffz\xe2\x82w\xf0\x9f\x98\x80\x80q\xc3"
	nul := append([]byte("start\x00"), bytes.Repeat([]byte{0, 1, 0x80, 0xff, 'k'}, 2000)...)
	return map[string][]byte{
		"empty":   {},
		"one":     []byte("é"),
		"mixed":   []byte(mixed),
		"long":    []byte(long),
		"tail":    []byte(long + tail),
		"nul":     nul,
		"invalid": []byte("bad\x80\x80\xff tail\xe2\x82"),
		"cut":     []byte(strings.Repeat("a", 8190) + "\xe2\x82"),
	}
}

func sameCat(got CatResult, err error, want CatResult, badOffset bool) bool {
	if badOffset {
		return err != nil && strings.Contains(err.Error(), "is inside a UTF-8 character")
	}
	return err == nil && bytes.Equal(got.Data, want.Data) && got.Size == want.Size && got.End == want.End &&
		got.Truncated == want.Truncated && got.BinaryNotice == want.BinaryNotice
}

// around lists the offsets of a file of size bytes that are near its ends and
// near the end of the probe.
func around(size int64) []int64 {
	var offsets []int64
	for _, o := range []int64{0, 1, 2, 3, 4, 8189, 8190, 8191, 8192, 8193, 8194, 8195, 8196, size - 4, size - 3, size - 2, size - 1, size} {
		if o >= 0 && o <= size && !slices.Contains(offsets, o) {
			offsets = append(offsets, o)
		}
	}
	return offsets
}

func TestCatFromTheStoreMatchesTheWholeFile(t *testing.T) {
	t.Parallel()
	s := projectStore(t)
	for name, data := range catSamples() {
		project := "apps/" + name
		plumbingFile(t, s, project, data)
		size := int64(len(data))
		for _, offset := range []int64{0, 1, 8191, 8196, size - 1, size} {
			if offset < 0 || offset > size {
				continue
			}
			for _, max := range []int64{1, 4, 9000} {
				for _, raw := range []bool{false, true} {
					input := CatOptions{Revision: "HEAD", Offset: offset, MaxBytes: max, Binary: raw}
					got, err := s.Cat(context.Background(), project, "f", input)
					if want, bad := catWhole(data, input); !sameCat(got, err, want, bad) {
						t.Fatalf("%s %+v: got %+v, %v; want %+v (bad offset %v)", name, input, got, err, want, bad)
					}
				}
			}
		}
	}
}

// Not parallel: it measures what the whole process allocates.
func TestCatSmallPageOfABigFileUsesLittleMemory(t *testing.T) {
	s := projectStore(t)
	content := bytes.Repeat([]byte("0123456789abcdef"), 60<<20/16)
	plumbingFile(t, s, "apps/big", content)
	size := int64(len(content))
	for _, offset := range []int64{0, size / 2, size - 10, size} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got, err := s.Cat(context.Background(), "apps/big", "f", CatOptions{Revision: "HEAD", Offset: offset, MaxBytes: 100})
		runtime.ReadMemStats(&after)
		if err != nil || !bytes.Equal(got.Data, content[offset:min(offset+100, size)]) || got.Size != size {
			t.Fatalf("offset %d: %d bytes of %d, %v", offset, len(got.Data), got.Size, err)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 2<<20 {
			t.Errorf("offset %d: a 100 byte page allocated %d bytes", offset, used)
		}
	}
}

// The same comparison for every offset and many page sizes, without git.
func TestCatPageMatchesTheWholeFile(t *testing.T) {
	t.Parallel()
	for name, data := range catSamples() {
		size := int64(len(data))
		offsets := around(size)
		for o := int64(0); o <= size; o++ {
			// Every offset of a small file, and of the parts that matter in a big one.
			if size < 200 || (o > 8180 && o < 8300) || o > size-60 || o%487 == 0 {
				offsets = append(offsets, o)
			}
		}
		for _, offset := range offsets {
			for _, max := range []int64{1, 2, 3, 4, 5, 7, 100, 8191, 8192, 8195, 8196, 20000} {
				for _, raw := range []bool{false, true} {
					input := CatOptions{Offset: offset, MaxBytes: max, Binary: raw}
					// HalfReader: a pipe may give less than is asked for.
					got, err := catPage(iotest.HalfReader(bytes.NewReader(data)), size, input)
					if want, bad := catWhole(data, input); !sameCat(got, err, want, bad) {
						t.Fatalf("%s %+v: got %+v, %v; want %+v (bad offset %v)", name, input, got, err, want, bad)
					}
				}
			}
		}
	}
}

// A blob read to its end is as long as its tree entry says.
func TestCatPageChecksTheSize(t *testing.T) {
	t.Parallel()
	for _, size := range []int64{1, 9, 10001, 20000} {
		input := CatOptions{Offset: size - 1, MaxBytes: 100}
		for _, length := range []int64{size - 1, size + 1} {
			data := bytes.Repeat([]byte("a"), int(length))
			if _, err := catPage(bytes.NewReader(data), size, input); err != errBlobSize {
				t.Errorf("a blob of %d bytes, %d expected: %v", length, size, err)
			}
		}
	}
}

// A client that follows the offsets of a text file or of any other always gets
// to the end, one whole character at least per page, and has the file.
func TestCatPagingAlwaysAdvances(t *testing.T) {
	t.Parallel()
	files := catSamples()
	for pad := 0; pad < 6; pad++ {
		// 2-, 3- and 4-byte characters at every distance from a page edge.
		files[fmt.Sprintf("edges-%d", pad)] = []byte(strings.Repeat("a", pad) + "é€𝄞𝄞€é" + "ab" + "𝄞a€a" + "é")
	}
	for name, data := range files {
		for max := int64(1); max <= 5; max++ {
			var offset int64
			var all []byte
			for {
				page, err := catPage(bytes.NewReader(data), int64(len(data)), CatOptions{Offset: offset, MaxBytes: max, Binary: true})
				if err != nil {
					t.Fatalf("%s, --max-bytes %d, --offset %d: %v", name, max, offset, err)
				}
				all = append(all, page.Data...)
				if int64(len(page.Data)) > max+3 || (utf8.Valid(data) && !utf8.Valid(page.Data)) {
					t.Fatalf("%s, --max-bytes %d, --offset %d: page %q", name, max, offset, page.Data)
				}
				if !page.Truncated {
					break
				}
				if page.End <= offset {
					t.Fatalf("%s, --max-bytes %d: stuck at offset %d", name, max, offset)
				}
				offset = page.End
			}
			if !bytes.Equal(all, data) {
				t.Fatalf("%s, --max-bytes %d: the pages make %d bytes of %d", name, max, len(all), len(data))
			}
		}
	}
}
