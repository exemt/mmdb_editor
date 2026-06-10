// Package mmdbwriter_test holds the black-box test suite for the mmdbwriter
// library. It lives in its own directory and imports the package as a consumer
// would, so the tests exercise only the public API — exactly what real callers
// get. Shared fixtures and helpers used across the suite live in this file.
package mmdbwriter_test

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"testing"

	mw "github.com/exemt/mmdb_editor/mmdbwriter"
)

// freshDBCopy copies a fixture from tests/testdata into the test's own
// temporary directory and returns the path to that private copy.
//
// Each test gets a clean, disposable copy (t.TempDir() is removed automatically
// when the test ends), so no test can corrupt the shared fixture on disk for
// other tests or future runs — even if a test later decides to open the file
// for writing.
func freshDBCopy(t *testing.T, name string) string {
	t.Helper()

	src := filepath.Join("testdata", name)
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("reading source fixture %s: %v", src, err)
	}

	dst := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatalf("writing private copy %s: %v", dst, err)
	}
	return dst
}

// loadFreshDB returns the bytes of a private, per-test copy of the named fixture.
func loadFreshDB(t *testing.T, name string) []byte {
	t.Helper()

	data, err := os.ReadFile(freshDBCopy(t, name))
	if err != nil {
		t.Fatalf("reading private copy of %s: %v", name, err)
	}
	return data
}

// country builds a minimal data payload carrying just a "country" code.
func country(code string) mw.DataType {
	return mw.NewMap().Set("country", mw.String(code))
}

// rng builds a Range from dotted-decimal start/end strings with a country code.
func rng(start, end, code string) mw.Range {
	return mw.Range{Start: net.ParseIP(start), End: net.ParseIP(end), Data: country(code)}
}

// countryOf reads the "country" code out of a data payload built by country().
func countryOf(d mw.DataType) string {
	m, ok := d.(*mw.Map)
	if !ok {
		return "<not-a-map>"
	}
	v, ok := m.Get("country")
	if !ok {
		return "<no-country>"
	}
	if s, ok := v.(mw.String); ok {
		return string(s)
	}
	return "<bad-country>"
}

// assertRanges checks that the set contains exactly the expected
// (start, end, country) tuples, in order.
func assertRanges(t *testing.T, rs *mw.RangeSet, want [][3]string) {
	t.Helper()
	got := rs.Ranges()
	if len(got) != len(want) {
		t.Fatalf("range count = %d, want %d\n got = %s", len(got), len(want), dumpRanges(rs))
	}
	for i, w := range want {
		gs, ge, gc := got[i].Start.String(), got[i].End.String(), countryOf(got[i].Data)
		if gs != w[0] || ge != w[1] || gc != w[2] {
			t.Errorf("range[%d] = (%s, %s, %s), want (%s, %s, %s)", i, gs, ge, gc, w[0], w[1], w[2])
		}
	}
}

// assertConflicts checks that an insert reported exactly the expected conflict
// pieces, in order. Each entry is (start, end, kept country, lost country).
func assertConflicts(t *testing.T, got []mw.Conflict, want [][4]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("conflict count = %d, want %d\n got = %s", len(got), len(want), dumpConflicts(got))
	}
	for i, w := range want {
		gs, ge := got[i].Start.String(), got[i].End.String()
		gk, gl := countryOf(got[i].Kept), countryOf(got[i].Lost)
		if gs != w[0] || ge != w[1] || gk != w[2] || gl != w[3] {
			t.Errorf("conflict[%d] = (%s, %s, kept=%s, lost=%s), want (%s, %s, kept=%s, lost=%s)",
				i, gs, ge, gk, gl, w[0], w[1], w[2], w[3])
		}
	}
}

// dumpConflicts renders a conflict list as a readable one-liner.
func dumpConflicts(conflicts []mw.Conflict) string {
	var b bytes.Buffer
	for _, c := range conflicts {
		b.WriteString("[")
		b.WriteString(c.Start.String())
		b.WriteString(" - ")
		b.WriteString(c.End.String())
		b.WriteString(" : kept=")
		b.WriteString(countryOf(c.Kept))
		b.WriteString(" lost=")
		b.WriteString(countryOf(c.Lost))
		b.WriteString("] ")
	}
	return b.String()
}

// dumpRanges renders a set as a readable one-liner for failure messages.
func dumpRanges(rs *mw.RangeSet) string {
	var b bytes.Buffer
	for _, r := range rs.Ranges() {
		b.WriteString("[")
		b.WriteString(r.Start.String())
		b.WriteString(" - ")
		b.WriteString(r.End.String())
		b.WriteString(" : ")
		b.WriteString(countryOf(r.Data))
		b.WriteString("] ")
	}
	return b.String()
}

// ipForIndex maps a sequence number to an IPv4 address by adding i to a base
// address, so a test can fabricate many distinct addresses cheaply.
func ipForIndex(base uint32, i uint32) net.IP {
	v := base + i
	return net.IPv4(byte(v>>24), byte(v>>16), byte(v>>8), byte(v)).To4()
}

// asUint coerces the various numeric types a decoded value may take into uint64.
func asUint(v interface{}) uint64 {
	switch n := v.(type) {
	case uint64:
		return n
	case uint32:
		return uint64(n)
	case uint16:
		return uint64(n)
	case int:
		return uint64(n)
	case float64:
		return uint64(n)
	}
	return 0
}

// summarizeMap renders a decoded lookup result compactly for log output.
func summarizeMap(v interface{}) string {
	m, ok := v.(map[string]interface{})
	if !ok {
		return "<not a map>"
	}
	out := "{"
	first := true
	for k, val := range m {
		if !first {
			out += ", "
		}
		switch tv := val.(type) {
		case string:
			out += k + ":" + tv
		case map[string]interface{}:
			out += k + ":{...}"
		default:
			out += k + ":<?>"
		}
		first = false
	}
	return out + "}"
}
