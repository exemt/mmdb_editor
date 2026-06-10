// This file covers the insert semantics fixed/added after the design review:
//
//   - Tree/Writer: nested CIDR inserts must not lose data (push-down + prune);
//   - RangeSet.Insert: overwrites are reported as conflicts;
//   - RangeSet.InsertFillGaps: existing data wins, holes are filled, rejected
//     pieces are reported;
//   - Delete after merge: original boundaries are gone (documented footgun);
//   - Map: encoding is canonical, so key insertion order does not matter.
package mmdbwriter_test

import (
	"bytes"
	"net"
	"testing"

	mw "github.com/exemt/mmdb_editor/mmdbwriter"
)

// --- Tree / Writer: nested networks ---

// TestWriterNestedSpecificThenBroad: a covering network inserted later must
// overwrite the more specific one entirely (last insert wins).
func TestWriterNestedSpecificThenBroad(t *testing.T) {
	w := mw.New(mw.Options{DatabaseType: "Nested-Test", IPVersion: 4})
	mustInsert(t, w, "1.0.0.0/25", country("UA"))
	mustInsert(t, w, "1.0.0.0/24", country("US")) // covers the /25, wins

	reader := writeAndReopen(t, w)
	assertCountry(t, reader, "1.0.0.1", "US")   // was UA, now US
	assertCountry(t, reader, "1.0.0.130", "US") // upper half of the /24
}

// TestWriterNestedBroadThenSpecific: a more specific network inserted later
// must win inside itself, while the rest of the broad network keeps its data.
func TestWriterNestedBroadThenSpecific(t *testing.T) {
	w := mw.New(mw.Options{DatabaseType: "Nested-Test", IPVersion: 4})
	mustInsert(t, w, "2.0.0.0/24", country("US"))
	mustInsert(t, w, "2.0.0.0/25", country("UA")) // splits the /24

	reader := writeAndReopen(t, w)
	assertCountry(t, reader, "2.0.0.1", "UA")   // inside the /25
	assertCountry(t, reader, "2.0.0.130", "US") // rest of the /24 keeps US
}

// TestWriterNestedDeep: pushing data down several levels. A /26 inserted into
// a /24 must leave all three remaining quarters owned by the original data.
func TestWriterNestedDeep(t *testing.T) {
	w := mw.New(mw.Options{DatabaseType: "Nested-Test", IPVersion: 4})
	mustInsert(t, w, "3.0.0.0/24", country("US"))
	mustInsert(t, w, "3.0.0.64/26", country("FR")) // second quarter

	reader := writeAndReopen(t, w)
	assertCountry(t, reader, "3.0.0.10", "US")  // 1st quarter
	assertCountry(t, reader, "3.0.0.70", "FR")  // 2nd quarter (inserted)
	assertCountry(t, reader, "3.0.0.130", "US") // 3rd quarter
	assertCountry(t, reader, "3.0.0.200", "US") // 4th quarter
}

// TestWriterReinsertSameNetwork: re-inserting the exact same network simply
// replaces its data.
func TestWriterReinsertSameNetwork(t *testing.T) {
	w := mw.New(mw.Options{DatabaseType: "Nested-Test", IPVersion: 4})
	mustInsert(t, w, "4.0.0.0/24", country("US"))
	mustInsert(t, w, "4.0.0.0/24", country("FR"))

	reader := writeAndReopen(t, w)
	assertCountry(t, reader, "4.0.0.42", "FR")
}

// --- RangeSet.Insert: conflict reporting ---

// TestInsertConflictReportBridgingScenario is the full scenario from the design
// review: US owns ranges A and B with a hole, UA bridges from the end of A into
// B. A big US insert spanning past B must absorb everything into one US range
// and report exactly one conflict — the UA span it destroyed.
func TestInsertConflictReportBridgingScenario(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.10", "1.0.0.20", "US"), // A
		rng("1.0.0.30", "1.0.0.40", "US"), // B
	})
	rs.Insert([]mw.Range{rng("1.0.0.21", "1.0.0.38", "UA")}) // bridges A->B

	conflicts, err := rs.Insert([]mw.Range{rng("1.0.0.10", "1.0.0.45", "US")})
	if err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.10", "1.0.0.45", "US"}})
	assertConflicts(t, conflicts, [][4]string{
		{"1.0.0.21", "1.0.0.38", "US", "UA"},
	})
	if err := rs.Validate(); err != nil {
		t.Fatal(err)
	}
}

// TestInsertSameDataReportsNoConflicts: covering existing ranges with the same
// data is an absorb, not an overwrite — nothing is lost, nothing is reported.
func TestInsertSameDataReportsNoConflicts(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.10", "1.0.0.20", "US"),
		rng("1.0.0.30", "1.0.0.40", "US"),
	})
	conflicts, err := rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.0.50", "US")})
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 0 {
		t.Errorf("same-data absorb reported conflicts: %s", dumpConflicts(conflicts))
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.0.50", "US"}})
}

// TestInsertConflictReportMultipleVictims: one insert overwriting several
// countries reports one piece per victim, in address order.
func TestInsertConflictReportMultipleVictims(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.0", "1.0.0.99", "FR"),
		rng("1.0.0.100", "1.0.0.199", "DE"),
		rng("1.0.0.200", "1.0.0.255", "US"),
	})

	conflicts, err := rs.Insert([]mw.Range{rng("1.0.0.50", "1.0.0.220", "US")})
	if err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{
		{"1.0.0.0", "1.0.0.49", "FR"},
		{"1.0.0.50", "1.0.0.255", "US"}, // merged with the old US tail
	})
	// FR and DE lost pieces; the old US tail was same-data, so no conflict there.
	assertConflicts(t, conflicts, [][4]string{
		{"1.0.0.50", "1.0.0.99", "US", "FR"},
		{"1.0.0.100", "1.0.0.199", "US", "DE"},
	})
}

// --- RangeSet.InsertFillGaps ---

// TestInsertFillGapsOnlyPaintsHoles: a fill-gaps insert spanning existing
// ranges must paint only the uncovered space and report the rejected pieces.
func TestInsertFillGapsOnlyPaintsHoles(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{
		rng("1.0.0.10", "1.0.0.20", "US"),
		rng("1.0.0.30", "1.0.0.40", "US"),
	})

	conflicts, err := rs.InsertFillGaps([]mw.Range{rng("1.0.0.0", "1.0.0.50", "UA")})
	if err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{
		{"1.0.0.0", "1.0.0.9", "UA"},   // gap before A
		{"1.0.0.10", "1.0.0.20", "US"}, // A untouched
		{"1.0.0.21", "1.0.0.29", "UA"}, // hole between A and B
		{"1.0.0.30", "1.0.0.40", "US"}, // B untouched
		{"1.0.0.41", "1.0.0.50", "UA"}, // tail after B
	})
	// The two spans where UA was rejected because US already owned the space.
	assertConflicts(t, conflicts, [][4]string{
		{"1.0.0.10", "1.0.0.20", "US", "UA"},
		{"1.0.0.30", "1.0.0.40", "US", "UA"},
	})
	if err := rs.Validate(); err != nil {
		t.Fatal(err)
	}
}

// TestInsertFillGapsIntoEmptySet: with nothing in the way, fill-gaps behaves
// exactly like Insert and reports no conflicts.
func TestInsertFillGapsIntoEmptySet(t *testing.T) {
	rs := mw.NewRangeSet(4)
	conflicts, err := rs.InsertFillGaps([]mw.Range{rng("1.0.0.0", "1.0.0.255", "UA")})
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 0 {
		t.Errorf("fill-gaps into empty set reported conflicts: %s", dumpConflicts(conflicts))
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.0.255", "UA"}})
}

// TestInsertFillGapsSameDataExtends: filling gaps around a same-data range
// extends it without reporting conflicts (nothing was rejected semantically:
// the space already carries the requested data).
func TestInsertFillGapsSameDataExtends(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("1.0.0.10", "1.0.0.20", "US")})

	conflicts, err := rs.InsertFillGaps([]mw.Range{rng("1.0.0.0", "1.0.0.30", "US")})
	if err != nil {
		t.Fatal(err)
	}
	if len(conflicts) != 0 {
		t.Errorf("same-data fill-gaps reported conflicts: %s", dumpConflicts(conflicts))
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.0.30", "US"}})
}

// TestInsertFillGapsBatchLastWins: inside a fill-gaps batch the later entry
// still wins contested gap space, mirroring Insert's within-batch rule. That
// internal resolution is NOT a conflict: the report only lists spans rejected
// because the set already owned them, and here the set was empty.
func TestInsertFillGapsBatchLastWins(t *testing.T) {
	rs := mw.NewRangeSet(4)
	conflicts, err := rs.InsertFillGaps([]mw.Range{
		rng("1.0.0.0", "1.0.0.255", "FR"),
		rng("1.0.0.100", "1.0.0.150", "DE"), // later -> wins the overlap
	})
	if err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{
		{"1.0.0.0", "1.0.0.99", "FR"},
		{"1.0.0.100", "1.0.0.150", "DE"},
		{"1.0.0.151", "1.0.0.255", "FR"},
	})
	if len(conflicts) != 0 {
		t.Errorf("within-batch override must not be reported as a conflict: %s", dumpConflicts(conflicts))
	}
}

// --- Delete vs merge: the documented identity footgun ---

// TestDeleteAfterMergeBoundariesGone documents that merging destroys range
// identity: two same-country inserts coalesce, the original boundaries no
// longer exist, so strict Delete finds nothing — and Carve is the right tool.
func TestDeleteAfterMergeBoundariesGone(t *testing.T) {
	rs := mw.NewRangeSet(4)
	rs.Insert([]mw.Range{rng("1.0.0.0", "1.0.0.99", "US")})
	rs.Insert([]mw.Range{rng("1.0.0.100", "1.0.0.255", "US")}) // merges with the first

	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.0.255", "US"}})

	// The boundary I inserted no longer exists -> strict Delete is a no-op.
	if n, err := rs.Delete([]mw.Range{span("1.0.0.0", "1.0.0.99")}); err != nil {
		t.Fatal(err)
	} else if n != 0 {
		t.Errorf("Delete removed %d ranges, want 0 (boundary destroyed by merge)", n)
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.0", "1.0.0.255", "US"}})

	// Carve removes the address space regardless of current boundaries.
	if err := rs.Carve([]mw.Range{span("1.0.0.0", "1.0.0.99")}); err != nil {
		t.Fatal(err)
	}
	assertRanges(t, rs, [][3]string{{"1.0.0.100", "1.0.0.255", "US"}})
}

// --- Map: canonical encoding ---

// TestMapKeyOrderIrrelevantForMerge: two payloads with identical key/value
// pairs added in different orders must be treated as equal data — adjacent
// ranges carrying them coalesce into one.
func TestMapKeyOrderIrrelevantForMerge(t *testing.T) {
	ab := mw.NewMap().Set("country", mw.String("US")).Set("city", mw.String("NYC"))
	ba := mw.NewMap().Set("city", mw.String("NYC")).Set("country", mw.String("US"))

	rs := mw.NewRangeSet(4)
	if _, err := rs.Insert([]mw.Range{
		{Start: net.ParseIP("1.0.0.0"), End: net.ParseIP("1.0.0.127"), Data: ab},
		{Start: net.ParseIP("1.0.0.128"), End: net.ParseIP("1.0.0.255"), Data: ba},
	}); err != nil {
		t.Fatal(err)
	}
	if rs.Len() != 1 {
		t.Fatalf("differently-ordered equal maps did not merge: %s", dumpRanges(rs))
	}
}

// TestMapKeyOrderIrrelevantForDedup: the same two payloads must also encode
// identically in the data section (deduplicated), and both halves must still
// resolve to the full payload after a round trip.
func TestMapKeyOrderIrrelevantForDedup(t *testing.T) {
	ab := mw.NewMap().Set("country", mw.String("US")).Set("city", mw.String("NYC"))
	ba := mw.NewMap().Set("city", mw.String("NYC")).Set("country", mw.String("US"))

	w1 := mw.New(mw.Options{DatabaseType: "Canon-Test", IPVersion: 4})
	mustInsert(t, w1, "1.0.0.0/25", ab)
	mustInsert(t, w1, "1.0.0.128/25", ba)
	var buf1 bytes.Buffer
	if _, err := w1.WriteTo(&buf1); err != nil {
		t.Fatal(err)
	}

	// Same database built with one shared payload: sizes must match, because
	// canonical encoding makes ab and ba byte-identical (deduplicated).
	w2 := mw.New(mw.Options{DatabaseType: "Canon-Test", IPVersion: 4})
	mustInsert(t, w2, "1.0.0.0/25", ab)
	mustInsert(t, w2, "1.0.0.128/25", ab)
	var buf2 bytes.Buffer
	if _, err := w2.WriteTo(&buf2); err != nil {
		t.Fatal(err)
	}
	if buf1.Len() != buf2.Len() {
		t.Errorf("file with reordered map is %d bytes, file with shared map is %d bytes — dedup failed",
			buf1.Len(), buf2.Len())
	}

	reader, err := mw.OpenReader(buf1.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"1.0.0.1", "1.0.0.200"} {
		m := mustLookupMap(t, reader, ip)
		if m["country"] != "US" || m["city"] != "NYC" {
			t.Errorf("Lookup(%s) = %v, want country=US city=NYC", ip, m)
		}
	}
}
