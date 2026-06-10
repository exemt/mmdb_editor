package mmdbwriter_test

import (
	"bytes"
	"math/rand"
	"net"
	"testing"

	mw "github.com/exemt/mmdb_editor/mmdbwriter"
)

// span builds a Range used for Carve/Delete where only the address bounds
// matter and the data payload is irrelevant.
func span(start, end string) mw.Range {
	return mw.Range{Start: net.ParseIP(start), End: net.ParseIP(end)}
}

// TestInsertMergeAdjacent: two back-to-back blocks of the same country must
// coalesce into one range (end+1 of the first equals the start of the second).
func TestInsertMergeAdjacent(t *testing.T) {
	rs := mw.NewRangeSet(4)
	conflicts, err := rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "US"),
		rng("1.0.1.0", "1.0.1.255", "US"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 0 {
		t.Errorf("insert into empty set reported %d conflicts, want 0", len(conflicts))
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.1.255", "US"}})
}

// TestInsertInsideIsNoop: inserting a block fully inside an existing range of
// the same country changes nothing.
func TestInsertInsideIsNoop(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.1.255", "US")})
	rs.Insert([]mw.Range{rng("1.0.0.100", "1.0.0.200", "US")})
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.1.255", "US"}})
}

// TestInsertAbsorbsMany: a large block of one country swallows several smaller
// same-country blocks (and the gaps between them) into a single range.
func TestInsertAbsorbsMany(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "US"),
		rng("1.0.2.0", "1.0.2.255", "US"),
		rng("1.0.4.0", "1.0.4.255", "US"),
	})
	if rs.Len() != 3 {
		t.Fatalf("expected 3 ranges, got %d: %s", rs.Len(), dumpRanges(rs))
	}
	rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.5.255", "US")})
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.5.255", "US"}})
}

// TestInsertExtends: an overlapping same-country block grows the existing range
// instead of creating a second one.
func TestInsertExtends(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.0.255", "US")})
	rs.Insert([]mw.Range{rng("1.0.0.128", "1.0.1.255", "US")})
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.1.255", "US"}})
}

// TestInsertConflictOverwrites: inserting a different country in the middle of
// an existing range carves the old one around the newcomer (overwrite), and
// the overwritten span is reported as a conflict.
func TestInsertConflictOverwrites(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.0.255", "US")})
	conflicts, err := rs.Insert([]mw.Range{rng("1.0.0.100", "1.0.0.150", "FR")})
	if err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{
		{"1.0.0.0", "1.0.0.99", "US"},
		{"1.0.0.100", "1.0.0.150", "FR"},
		{"1.0.0.151", "1.0.0.255", "US"},
	})
	assertConflicts(t, conflicts, [][4]string{
		{"1.0.0.100", "1.0.0.150", "FR", "US"},
	})
}

// TestInsertBatchLastWins: within a single batch, a later entry wins the overlap
// against an earlier one of a different country.
func TestInsertBatchLastWins(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "US"),
		rng("1.0.0.50", "1.0.0.150", "FR"), // declared later -> wins the overlap
	})
	assertRanges(t, rs, [][3]string{
		{"1.0.0.0", "1.0.0.49", "US"},
		{"1.0.0.50", "1.0.0.150", "FR"},
		{"1.0.0.151", "1.0.0.255", "US"},
	})
}

// TestInsertEmptyBatch: inserting an empty (or nil) slice is a harmless no-op.
func TestInsertEmptyBatch(t *testing.T) {
	rs := mw.NewRangeSet(4)
	if _, err := rs.Insert(nil); err != nil {
		t.Fatalf("insert nil: %v", err)
	}
	if _, err := rs.Insert([]mw.Range{}); err != nil {
		t.Fatalf("insert empty: %v", err)
	}
	if rs.Len() != 0 {
		t.Errorf("expected empty set, got %d ranges", rs.Len())
	}
}

// TestInsertValidationErrors: malformed input is rejected with an error rather
// than silently corrupting the set — reversed bounds, nil data, and an address
// of the wrong IP family.
func TestInsertValidationErrors(t *testing.T) {
	rs := mw.NewRangeSet(4)

	if _, err := rs.Insert([]mw.Range{{Start: net.ParseIP("1.0.0.10"), End: net.ParseIP("1.0.0.1"), Data: country("X")}}); err == nil {
		t.Error("expected error for start > end")
	}
	if _, err := rs.Insert([]mw.Range{{Start: net.ParseIP("1.0.0.0"), End: net.ParseIP("1.0.0.1"), Data: nil}}); err == nil {
		t.Error("expected error for nil data")
	}
	if _, err := rs.Insert([]mw.Range{{Start: net.ParseIP("2001:db8::1"), End: net.ParseIP("2001:db8::2"), Data: country("X")}}); err == nil {
		t.Error("expected error inserting an IPv6 range into an IPv4 set")
	}
	if rs.Len() != 0 {
		t.Errorf("set should be untouched after errors, got %d ranges", rs.Len())
	}
}

// TestInsertSingleOwnerExclusive proves the core ownership rule: when several
// countries claim overlapping space, each new insert strips the contested
// addresses from whoever held them before. The result is a clean partition and
// Validate agrees no address is double-owned.
func TestInsertSingleOwnerExclusive(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.0.255", "US")})
	rs.Insert([]mw.Range{rng("1.0.0.100", "1.0.0.200", "FR")})
	rs.Insert([]mw.Range{rng("1.0.0.150", "1.0.0.255", "DE")})

	assertRanges(t, rs, [][3]string{
		{"1.0.0.0", "1.0.0.99", "US"},
		{"1.0.0.100", "1.0.0.149", "FR"},
		{"1.0.0.150", "1.0.0.255", "DE"},
	})
	if err := rs.Validate(); err != nil {
		t.Fatalf("invariant violated: %v", err)
	}
}

// TestSingleOwnerSurvivesSerialization confirms exclusivity holds end to end:
// after writing to a real .mmdb and reading back, each address resolves to the
// single country that should own it.
func TestSingleOwnerSurvivesSerialization(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.0.255", "US")})
	rs.Insert([]mw.Range{rng("1.0.0.100", "1.0.0.200", "FR")})

	var buf bytes.Buffer
	if _, err := rs.WriteTo(&buf, mw.Options{DatabaseType: "Owner-Test"}); err != nil {
		t.Fatal(err)
	}
	reader, err := mw.OpenReader(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for ip, want := range map[string]string{"1.0.0.50": "US", "1.0.0.150": "FR", "1.0.0.250": "US"} {
		assertCountry(t, reader, ip, want)
	}
}

// TestInsertSingleOwnerProperty is a randomized property test: it inserts a few
// hundred random, overlapping country ranges into a small address space, then
// checks for every address that (1) the set never double-owns it (Validate) and
// (2) the owner matches an independent brute-force "last range wins" computation.
func TestInsertSingleOwnerProperty(t *testing.T) {
	const space = 1024
	const numRanges = 300
	const base = uint32(0x0A000000) // 10.0.0.0

	countries := []string{"US", "FR", "DE", "JP", "BR"}
	gen := rand.New(rand.NewSource(42))

	type input struct {
		lo, hi int
		c      string
	}
	inputs := make([]input, 0, numRanges)
	batch := make([]mw.Range, 0, numRanges)
	for i := 0; i < numRanges; i++ {
		a, b := gen.Intn(space), gen.Intn(space)
		if a > b {
			a, b = b, a
		}
		c := countries[gen.Intn(len(countries))]
		inputs = append(inputs, input{a, b, c})
		batch = append(batch, mw.Range{Start: ipForIndex(base, uint32(a)), End: ipForIndex(base, uint32(b)), Data: country(c)})
	}

	rs := mw.NewRangeSet(4)
	if _, err := rs.Insert(batch); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if err := rs.Validate(); err != nil {
		t.Fatalf("invariant violated: %v", err)
	}

	got := rs.Ranges()
	ownerInSet := func(off int) string {
		ip := ipForIndex(base, uint32(off))
		for _, r := range got {
			if bytes.Compare(ip, r.Start.To4()) >= 0 && bytes.Compare(ip, r.End.To4()) <= 0 {
				return countryOf(r.Data)
			}
		}
		return ""
	}
	ownerExpected := func(off int) string {
		owner := ""
		for _, in := range inputs {
			if off >= in.lo && off <= in.hi {
				owner = in.c
			}
		}
		return owner
	}
	for off := 0; off < space; off++ {
		if g, w := ownerInSet(off), ownerExpected(off); g != w {
			t.Fatalf("address offset %d: set owner = %q, want %q", off, g, w)
		}
	}
}

// TestDeleteStrict: Delete only removes ranges whose start AND end match exactly.
// A partial range is left untouched.
func TestDeleteStrict(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "US"),
		rng("2.0.0.0", "2.0.0.255", "FR"),
	})

	if n, _ := rs.Delete([]mw.Range{span("1.0.0.0", "1.0.0.128")}); n != 0 {
		t.Errorf("partial range deleted %d, want 0", n)
	}
	if n, _ := rs.Delete([]mw.Range{span("2.0.0.0", "2.0.0.255")}); n != 1 {
		t.Errorf("exact range deleted %d, want 1", n)
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.0.255", "US"}})
}

// TestDeleteBatch: a single Delete call removes every exact match in the batch,
// ignores entries that are not present, and reports the true removal count.
func TestDeleteBatch(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "A"),
		rng("2.0.0.0", "2.0.0.255", "B"),
		rng("3.0.0.0", "3.0.0.255", "C"),
	})

	removed, err := rs.Delete([]mw.Range{
		span("1.0.0.0", "1.0.0.255"), // present
		span("9.9.9.0", "9.9.9.255"), // absent -> ignored
		span("3.0.0.0", "3.0.0.255"), // present
	})
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Errorf("removed = %d, want 2", removed)
	}
	assertRanges(t, rs, [][3]string{{"2.0.0.0", "2.0.0.255", "B"}})
}

// TestSubtractHole: removing a chunk from the middle of a range yields the two
// surviving side pieces with a hole between them.
func TestSubtractHole(t *testing.T) {
	rs := mw.NewRangeSet(4)
	pieces, err := rs.Subtract(rng("10.0.0.0", "10.0.0.255", "US"), span("10.0.0.100", "10.0.0.150"))
	if err != nil {
		t.Fatal(err)
	}
	if len(pieces) != 2 {
		t.Fatalf("expected 2 pieces, got %d", len(pieces))
	}
	if pieces[0].Start.String() != "10.0.0.0" || pieces[0].End.String() != "10.0.0.99" {
		t.Errorf("left piece = %s-%s", pieces[0].Start, pieces[0].End)
	}
	if pieces[1].Start.String() != "10.0.0.151" || pieces[1].End.String() != "10.0.0.255" {
		t.Errorf("right piece = %s-%s", pieces[1].Start, pieces[1].End)
	}
}

// TestSubtractSide: cutting from one edge leaves a single remaining piece.
func TestSubtractSide(t *testing.T) {
	rs := mw.NewRangeSet(4)
	pieces, _ := rs.Subtract(rng("10.0.0.0", "10.0.0.255", "US"), span("10.0.0.0", "10.0.0.100"))
	if len(pieces) != 1 {
		t.Fatalf("expected 1 piece, got %d", len(pieces))
	}
	if pieces[0].Start.String() != "10.0.0.101" || pieces[0].End.String() != "10.0.0.255" {
		t.Errorf("piece = %s-%s", pieces[0].Start, pieces[0].End)
	}
}

// TestSubtractInnerCoversOuter: subtracting a range that fully covers the outer
// range leaves nothing.
func TestSubtractInnerCoversOuter(t *testing.T) {
	rs := mw.NewRangeSet(4)
	pieces, _ := rs.Subtract(rng("10.0.0.0", "10.0.0.255", "US"), span("10.0.0.0", "10.0.0.255"))
	if len(pieces) != 0 {
		t.Fatalf("expected 0 pieces, got %d", len(pieces))
	}
}

// TestSubtractNoOverlap: subtracting a disjoint range returns the outer range
// unchanged.
func TestSubtractNoOverlap(t *testing.T) {
	rs := mw.NewRangeSet(4)
	pieces, _ := rs.Subtract(rng("10.0.0.0", "10.0.0.100", "US"), span("10.0.0.200", "10.0.0.255"))
	if len(pieces) != 1 {
		t.Fatalf("expected 1 piece, got %d", len(pieces))
	}
	if pieces[0].Start.String() != "10.0.0.0" || pieces[0].End.String() != "10.0.0.100" {
		t.Errorf("piece = %s-%s, want unchanged", pieces[0].Start, pieces[0].End)
	}
}

// TestCarveCutsHole: Carve removes a span from the middle of a stored range,
// leaving two pieces with a hole.
func TestCarveCutsHole(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("4.0.0.0", "4.0.0.255", "DE")})
	if err := rs.Carve([]mw.Range{span("4.0.0.10", "4.0.0.20")}); err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{
		{"4.0.0.0", "4.0.0.9", "DE"},
		{"4.0.0.21", "4.0.0.255", "DE"},
	})
}

// TestCarveEntireRange: carving a span equal to a whole range removes it.
func TestCarveEntireRange(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("4.0.0.0", "4.0.0.255", "DE")})
	if err := rs.Carve([]mw.Range{span("4.0.0.0", "4.0.0.255")}); err != nil {
		t.Fatal(err)
	}
	if rs.Len() != 0 {
		t.Errorf("expected empty set, got %s", dumpRanges(rs))
	}
}

// TestCarveSpanningMultiple: a single carve that reaches across two ranges trims
// both of them at once.
func TestCarveSpanningMultiple(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "US"),
		rng("1.0.2.0", "1.0.2.255", "FR"),
	})
	if err := rs.Carve([]mw.Range{span("1.0.0.200", "1.0.2.100")}); err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{
		{"1.0.0.0", "1.0.0.199", "US"},
		{"1.0.2.101", "1.0.2.255", "FR"},
	})
}

// TestCarveNoOverlap: carving a span that intersects nothing leaves the set as is.
func TestCarveNoOverlap(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.0.255", "US")})
	if err := rs.Carve([]mw.Range{span("2.0.0.0", "2.0.0.255")}); err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.0.255", "US"}})
}

// TestMergeStandalone: after manually poking a hole and refilling it with the
// same country, the standalone Merge stitches the equal-data neighbours back
// into one range.
func TestMergeStandalone(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("5.0.0.0", "5.0.0.255", "IT")})
	rs.Carve([]mw.Range{span("5.0.0.100", "5.0.0.100")})
	if rs.Len() != 2 {
		t.Fatalf("expected 2 ranges after carve, got %d", rs.Len())
	}
	rs.Insert([]mw.Range{rng("5.0.0.100", "5.0.0.100", "IT")})
	rs.Merge()
	assertRanges(t, rs, [][3]string{{"5.0.0.0", "5.0.0.255", "IT"}})
}

// TestMergeKeepsDifferentCountriesSeparate: adjacent ranges that belong to
// different countries must NOT be merged, even though they touch.
func TestMergeKeepsDifferentCountriesSeparate(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.127", "US"),
		rng("1.0.0.128", "1.0.0.255", "FR"),
	})
	rs.Merge()
	assertRanges(t, rs, [][3]string{
		{"1.0.0.0", "1.0.0.127", "US"},
		{"1.0.0.128", "1.0.0.255", "FR"},
	})
}

// TestMergeKeepsGappedRangesSeparate: same-country ranges separated by a gap are
// distinct and must stay distinct (merging only joins overlaps/adjacencies).
func TestMergeKeepsGappedRangesSeparate(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.100", "US"),
		rng("1.0.0.200", "1.0.0.255", "US"),
	})
	rs.Merge()
	if rs.Len() != 2 {
		t.Errorf("expected 2 gapped ranges, got %d: %s", rs.Len(), dumpRanges(rs))
	}
}

// TestRangeFromCIDR: the CIDR convenience constructor computes the right
// inclusive bounds, and a range built that way round-trips through a database.
func TestRangeFromCIDR(t *testing.T) {
	r, err := mw.RangeFromCIDR("10.0.0.0/24", country("US"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Start.String() != "10.0.0.0" || r.End.String() != "10.0.0.255" {
		t.Fatalf("CIDR bounds = %s-%s, want 10.0.0.0-10.0.0.255", r.Start, r.End)
	}

	rs := mw.NewRangeSet(4)
	if _, err := rs.Insert([]mw.Range{r}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := rs.WriteTo(&buf, mw.Options{DatabaseType: "CIDR-Test"}); err != nil {
		t.Fatal(err)
	}
	reader, err := mw.OpenReader(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	assertCountry(t, reader, "10.0.0.123", "US")
}

// TestValidateOnCleanSet: a set built only through the public operations always
// satisfies its invariant.
func TestValidateOnCleanSet(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "US"),
		rng("3.0.0.0", "3.0.0.255", "FR"),
	})
	rs.Carve([]mw.Range{span("1.0.0.10", "1.0.0.20")})
	if err := rs.Validate(); err != nil {
		t.Errorf("clean set failed validation: %v", err)
	}
}

// TestRangeSetIPv6: the whole range pipeline (insert, carve, serialize, lookup)
// works on a 128-bit IPv6 set, not just IPv4.
func TestRangeSetIPv6(t *testing.T) {
	rs := mw.NewRangeSet(6)
	if _, err := rs.Insert([]mw.Range{
		{Start: net.ParseIP("2001:db8::"), End: net.ParseIP("2001:db8::ffff"), Data: country("DOC")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rs.Carve([]mw.Range{span("2001:db8::10", "2001:db8::1f")}); err != nil {
		t.Fatal(err)
	}
	if err := rs.Validate(); err != nil {
		t.Fatalf("invariant violated: %v", err)
	}

	var buf bytes.Buffer
	if _, err := rs.WriteTo(&buf, mw.Options{DatabaseType: "v6-RangeSet"}); err != nil {
		t.Fatal(err)
	}
	reader, err := mw.OpenReader(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	assertCountry(t, reader, "2001:db8::5", "DOC")
	assertCountry(t, reader, "2001:db8::100", "DOC")
	if res, _ := reader.Lookup("2001:db8::15"); res != nil {
		t.Errorf("carved IPv6 address resolved to %v, want nil", res)
	}
}

// TestRangeSetRoundTripToMMDB combines several operations (merge on insert plus a
// carved hole) and verifies the serialized database reflects all of them.
func TestRangeSetRoundTripToMMDB(t *testing.T) {
	rs := mw.NewRangeSet(4)
	if _, err := rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "US"),
		rng("1.0.1.0", "1.0.1.255", "US"), // merges with the previous block
		rng("2.0.0.0", "2.0.0.255", "FR"),
		rng("4.0.0.0", "4.0.0.255", "DE"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := rs.Carve([]mw.Range{span("4.0.0.10", "4.0.0.20")}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if _, err := rs.WriteTo(&buf, mw.Options{DatabaseType: "RangeSet-Test"}); err != nil {
		t.Fatal(err)
	}
	reader, err := mw.OpenReader(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ ip, want string }{
		{"1.0.0.50", "US"},
		{"1.0.1.200", "US"}, // merged region
		{"2.0.0.1", "FR"},
		{"4.0.0.5", "DE"},
		{"4.0.0.25", "DE"},
	} {
		assertCountry(t, reader, c.ip, c.want)
	}
	for _, ip := range []string{"4.0.0.15", "8.8.8.8"} { // carved hole, never inserted
		if res, _ := reader.Lookup(ip); res != nil {
			t.Errorf("Lookup(%s) = %v, want nil", ip, res)
		}
	}
}
