package mmdbwriter_test

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	mw "github.com/exemt/mmdb_editor/mmdbwriter"
)

// The stress tests push the data structures far past the unit-test fixtures to
// catch quadratic blow-ups, excessive allocation, and bugs that only show up at
// scale. They are skipped under `go test -short`, so the everyday suite stays
// fast. Run them explicitly with, for example:
//
//	go test ./tests/ -run TestStress -v
//	go test ./tests/ -run TestStress -v -timeout 10m

// TestStressRangeSetInsert1M inserts one million tiny, non-overlapping ranges in
// a single batch and checks they all survive distinctly. This is the real test
// of the sweep-line Insert: a naive re-scan-per-range implementation would be
// O(n^2) and never finish; the sweep line is O(n log n). The ranges are spaced
// two apart so none touch, so the final count must be exactly one million.
func TestStressRangeSetInsert1M(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 1M insert stress test in -short mode")
	}

	const n = 1_000_000
	const base = uint32(0x0A000000) // 10.0.0.0

	ranges := make([]mw.Range, 0, n)
	for i := uint32(0); i < n; i++ {
		start := ipForIndex(base, i*2)
		ranges = append(ranges, mw.Range{
			Start: start,
			End:   start,
			Data:  mw.NewMap().Set("country", mw.String("US")).Set("idx", mw.Uint32(i)),
		})
	}

	rs := mw.NewRangeSet(4)
	t0 := time.Now()
	if _, err := rs.Insert(ranges); err != nil {
		t.Fatalf("bulk insert: %v", err)
	}
	t.Logf("inserted %d ranges in %s", n, time.Since(t0))

	if rs.Len() != n {
		t.Fatalf("expected %d ranges, got %d", n, rs.Len())
	}
	if err := rs.Validate(); err != nil {
		t.Fatalf("invariant violated: %v", err)
	}

	got := rs.Ranges()
	for _, i := range []int{0, 1, n / 2, n - 1} {
		if want := ipForIndex(base, uint32(i)*2).String(); got[i].Start.String() != want {
			t.Errorf("range[%d] start = %s, want %s", i, got[i].Start, want)
		}
	}
}

// TestStressRangeSetInsertCoalesces is the mirror image: a million *adjacent*
// same-country ranges must collapse into a single range. This proves the merge
// step scales and that adjacency (end+1 == next start) is detected across a huge
// run.
func TestStressRangeSetInsertCoalesces(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 1M coalesce stress test in -short mode")
	}

	const n = 1_000_000
	const base = uint32(0x14000000) // 20.0.0.0
	us := mw.NewMap().Set("country", mw.String("US"))

	ranges := make([]mw.Range, 0, n)
	for i := uint32(0); i < n; i++ {
		ip := ipForIndex(base, i)
		ranges = append(ranges, mw.Range{Start: ip, End: ip, Data: us})
	}

	rs := mw.NewRangeSet(4)
	t0 := time.Now()
	if _, err := rs.Insert(ranges); err != nil {
		t.Fatalf("bulk insert: %v", err)
	}
	t.Logf("inserted+coalesced %d adjacent ranges in %s", n, time.Since(t0))

	if rs.Len() != 1 {
		t.Fatalf("expected 1 coalesced range, got %d", rs.Len())
	}
	r := rs.Ranges()[0]
	if r.Start.String() != ipForIndex(base, 0).String() || r.End.String() != ipForIndex(base, n-1).String() {
		t.Errorf("coalesced range = %s-%s", r.Start, r.End)
	}
}

// TestStressRangeSetDelete builds a large set and then strictly deletes half of
// it in one batch, confirming exact-match deletion stays fast at scale (it must
// be a single linear pass, not a scan per delete) and the right ranges survive.
func TestStressRangeSetDelete(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping delete stress test in -short mode")
	}

	const n = 500_000
	const base = uint32(0x1E000000) // 30.0.0.0

	all := make([]mw.Range, 0, n)
	for i := uint32(0); i < n; i++ {
		ip := ipForIndex(base, i*2)
		all = append(all, mw.Range{Start: ip, End: ip, Data: mw.NewMap().Set("idx", mw.Uint32(i))})
	}
	rs := mw.NewRangeSet(4)
	if _, err := rs.Insert(all); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if rs.Len() != n {
		t.Fatalf("setup: expected %d, got %d", n, rs.Len())
	}

	toDelete := make([]mw.Range, 0, n/2)
	for i := 0; i < n; i += 2 {
		toDelete = append(toDelete, all[i])
	}

	t0 := time.Now()
	removed, err := rs.Delete(toDelete)
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	t.Logf("deleted %d of %d ranges in %s", removed, n, time.Since(t0))

	if removed != n/2 {
		t.Errorf("removed = %d, want %d", removed, n/2)
	}
	if rs.Len() != n-n/2 {
		t.Errorf("remaining = %d, want %d", rs.Len(), n-n/2)
	}
}

// TestStressWriterSerialize builds a database with tens of thousands of networks,
// serializes it to a real .mmdb byte image, reads it back, and verifies random
// lookups. This exercises the heavy machinery the RangeSet tests skip: trie
// construction, BFS node numbering, record packing and the data section.
//
// Contiguous /24 blocks share long bit prefixes, so the trie stays compact while
// still holding tens of thousands of leaves — a realistic country/city shape.
func TestStressWriterSerialize(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping writer serialization stress test in -short mode")
	}

	const blocks = 50_000

	w := mw.New(mw.Options{DatabaseType: "Stress-City", IPVersion: 4, RecordSize: mw.RecordSize28})

	t0 := time.Now()
	for i := 0; i < blocks; i++ {
		a := 10 + (i >> 16)
		b := (i >> 8) & 0xFF
		c := i & 0xFF
		cidr := fmt.Sprintf("%d.%d.%d.0/24", a, b, c)
		if err := w.Insert(cidr, mw.NewMap().Set("country", mw.String("US")).Set("block", mw.Uint32(uint32(i)))); err != nil {
			t.Fatalf("insert %s: %v", cidr, err)
		}
	}
	t.Logf("inserted %d /24 blocks in %s", blocks, time.Since(t0))

	var buf bytes.Buffer
	t1 := time.Now()
	size, err := w.WriteTo(&buf)
	if err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	t.Logf("serialized %d bytes in %s", size, time.Since(t1))

	reader, err := mw.OpenReader(buf.Bytes())
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	for _, i := range []int{0, 123, blocks / 2, blocks - 1} {
		a := 10 + (i >> 16)
		b := (i >> 8) & 0xFF
		c := i & 0xFF
		ip := fmt.Sprintf("%d.%d.%d.42", a, b, c)
		m := mustLookupMap(t, reader, ip)
		if got := asUint(m["block"]); got != uint64(i) {
			t.Errorf("lookup %s: block = %d, want %d", ip, got, i)
		}
	}
}
