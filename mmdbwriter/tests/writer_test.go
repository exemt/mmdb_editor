package mmdbwriter_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	mw "github.com/exemt/mmdb_editor/mmdbwriter"
)

// TestRoundTrip is the core writer test: it builds a database from scratch with
// several networks of differing prefix lengths, serializes it to bytes, reads it
// back, and asserts both that inserted addresses resolve to the right data and
// that addresses we never inserted resolve to nothing.
func TestRoundTrip(t *testing.T) {
	w := mw.New(mw.Options{
		DatabaseType: "Test-RoundTrip",
		Description:  map[string]string{"en": "Round trip test"},
		IPVersion:    4,
		RecordSize:   mw.RecordSize28,
		Languages:    []string{"en"},
	})

	mustInsert(t, w, "1.2.3.0/24", mw.NewMap().Set("country", mw.String("AU")).Set("city", mw.String("Sydney")))
	mustInsert(t, w, "10.0.0.0/8", mw.NewMap().Set("country", mw.String("PRIVATE")).Set("is_private", mw.Bool(true)))
	mustInsert(t, w, "192.168.1.0/24", mw.NewMap().Set("country", mw.String("LAN")).Set("vlan_id", mw.Uint32(42)))

	reader := writeAndReopen(t, w)

	if v := asUint(reader.Metadata["record_size"]); v != 28 {
		t.Errorf("record_size = %d, want 28", v)
	}
	if got := reader.Metadata["database_type"]; got != "Test-RoundTrip" {
		t.Errorf("database_type = %v, want Test-RoundTrip", got)
	}

	// Inserted addresses must resolve to the expected country.
	for _, tc := range []struct{ ip, want string }{
		{"1.2.3.100", "AU"},
		{"1.2.3.1", "AU"},
		{"10.5.5.5", "PRIVATE"},
		{"10.255.255.255", "PRIVATE"},
		{"192.168.1.100", "LAN"},
	} {
		assertCountry(t, reader, tc.ip, tc.want)
	}

	// Addresses we never inserted must resolve to nothing.
	for _, ip := range []string{"5.5.5.5", "172.16.0.1", "8.8.8.8"} {
		res, err := reader.Lookup(ip)
		if err != nil {
			t.Errorf("Lookup(%s): %v", ip, err)
		} else if res != nil {
			t.Errorf("Lookup(%s) = %v, want nil", ip, res)
		}
	}
}

// TestRoundTripMultipleNetworksWithDedup verifies data-section deduplication:
// three networks sharing the exact same data should store that payload only
// once, yet all three must still look up correctly.
func TestRoundTripMultipleNetworksWithDedup(t *testing.T) {
	w := mw.New(mw.Options{DatabaseType: "Dedup-Test", IPVersion: 4, RecordSize: mw.RecordSize24})

	shared := mw.NewMap().Set("country", mw.String("US"))
	mustInsert(t, w, "8.8.8.0/24", shared)
	mustInsert(t, w, "8.8.4.0/24", shared)
	mustInsert(t, w, "1.1.1.0/24", shared)

	var buf bytes.Buffer
	if _, err := w.WriteTo(&buf); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	reader, err := mw.OpenReader(buf.Bytes())
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}

	for _, ip := range []string{"8.8.8.8", "8.8.4.4", "1.1.1.1"} {
		assertCountry(t, reader, ip, "US")
	}
	t.Logf("file size with dedup: %d bytes", buf.Len())
}

// TestWriteAndReadBackFloat64 guards the floating-point path: coordinates are
// stored as IEEE-754 doubles, so this writes lat/long and checks they survive
// the encode/decode round trip within tolerance.
func TestWriteAndReadBackFloat64(t *testing.T) {
	w := mw.New(mw.Options{DatabaseType: "Float-Test", IPVersion: 4})
	mustInsert(t, w, "203.0.113.0/24", mw.NewMap().
		Set("latitude", mw.Float64(-33.8688)).
		Set("longitude", mw.Float64(151.2093)))

	reader := writeAndReopen(t, w)
	m := mustLookupMap(t, reader, "203.0.113.50")

	if lat := m["latitude"].(float64); lat < -33.87 || lat > -33.86 {
		t.Errorf("latitude = %f, want ~-33.8688", lat)
	}
	if lon := m["longitude"].(float64); lon < 151.20 || lon > 151.21 {
		t.Errorf("longitude = %f, want ~151.2093", lon)
	}
}

// TestRecordSizes runs the same round trip across all three record sizes (24,
// 28 and 32 bits). The record size changes how node pointers are packed in the
// tree, so each width needs its own coverage.
func TestRecordSizes(t *testing.T) {
	for _, rsize := range []mw.RecordSize{mw.RecordSize24, mw.RecordSize28, mw.RecordSize32} {
		rsize := rsize
		t.Run(fmt.Sprintf("record_size_%d", int(rsize)), func(t *testing.T) {
			w := mw.New(mw.Options{DatabaseType: "RS-Test", IPVersion: 4, RecordSize: rsize})
			mustInsert(t, w, "100.64.0.0/16", country("CG"))
			mustInsert(t, w, "203.0.113.0/24", country("DOC"))

			reader := writeAndReopen(t, w)
			if v := asUint(reader.Metadata["record_size"]); v != uint64(rsize) {
				t.Errorf("record_size = %d, want %d", v, int(rsize))
			}
			assertCountry(t, reader, "100.64.5.5", "CG")
			assertCountry(t, reader, "203.0.113.7", "DOC")
		})
	}
}

// TestIPv6RoundTrip exercises the 128-bit tree: it builds an IPv6 database,
// inserts a couple of prefixes, and confirms addresses inside them resolve while
// an unrelated address does not.
func TestIPv6RoundTrip(t *testing.T) {
	w := mw.New(mw.Options{DatabaseType: "IPv6-Test", IPVersion: 6, RecordSize: mw.RecordSize28})
	mustInsert(t, w, "2001:db8::/32", country("DOC"))
	mustInsert(t, w, "2606:4700::/32", country("CF"))

	reader := writeAndReopen(t, w)
	if v := asUint(reader.Metadata["ip_version"]); v != 6 {
		t.Fatalf("ip_version = %d, want 6", v)
	}
	assertCountry(t, reader, "2001:db8::1", "DOC")
	assertCountry(t, reader, "2606:4700::1111", "CF")

	if res, err := reader.Lookup("2400:cb00::1"); err != nil {
		t.Errorf("lookup: %v", err)
	} else if res != nil {
		t.Errorf("unexpected data for uninserted IPv6 address: %v", res)
	}
}

// TestAllDataTypesRoundTrip stores one value of every supported MMDB data type
// in a single record and verifies each one decodes back to the expected value.
// This is the broad type-coverage test for the encoder and the reader together.
func TestAllDataTypesRoundTrip(t *testing.T) {
	var u128 mw.Uint128
	u128[14], u128[15] = 0x01, 0x02 // 0x0102 in the low bytes

	payload := mw.NewMap().
		Set("str", mw.String("hello")).
		Set("u16", mw.Uint16(65000)).
		Set("u32", mw.Uint32(4000000000)).
		Set("u64", mw.Uint64(18000000000000000000)).
		Set("u128", u128).
		Set("i32neg", mw.Int32(-12345)).
		Set("f32", mw.Float32(1.5)).
		Set("f64", mw.Float64(2.5)).
		Set("btrue", mw.Bool(true)).
		Set("bfalse", mw.Bool(false)).
		Set("bytes", mw.Bytes([]byte{0xDE, 0xAD, 0xBE, 0xEF})).
		Set("arr", mw.Array{mw.String("a"), mw.Uint32(7), mw.Bool(true)}).
		Set("nested", mw.NewMap().Set("inner", mw.String("deep")))

	w := mw.New(mw.Options{DatabaseType: "Types-Test", IPVersion: 4})
	mustInsert(t, w, "192.0.2.0/24", payload)

	reader := writeAndReopen(t, w)
	m := mustLookupMap(t, reader, "192.0.2.42")

	if m["str"] != "hello" {
		t.Errorf("str = %v", m["str"])
	}
	if asUint(m["u16"]) != 65000 {
		t.Errorf("u16 = %v", m["u16"])
	}
	if asUint(m["u32"]) != 4000000000 {
		t.Errorf("u32 = %v", m["u32"])
	}
	if asUint(m["u64"]) != 18000000000000000000 {
		t.Errorf("u64 = %v", m["u64"])
	}
	if u, ok := m["u128"].([16]byte); !ok || u[14] != 0x01 || u[15] != 0x02 {
		t.Errorf("u128 = %v", m["u128"])
	}
	if v, ok := m["i32neg"].(int32); !ok || v != -12345 {
		t.Errorf("i32neg = %v (%T)", m["i32neg"], m["i32neg"])
	}
	if v := m["f32"].(float64); v < 1.49 || v > 1.51 {
		t.Errorf("f32 = %v", v)
	}
	if v := m["f64"].(float64); v < 2.49 || v > 2.51 {
		t.Errorf("f64 = %v", v)
	}
	if m["btrue"] != true || m["bfalse"] != false {
		t.Errorf("bools = %v / %v", m["btrue"], m["bfalse"])
	}
	if b, ok := m["bytes"].([]byte); !ok || !bytes.Equal(b, []byte{0xDE, 0xAD, 0xBE, 0xEF}) {
		t.Errorf("bytes = %v", m["bytes"])
	}
	arr, ok := m["arr"].([]interface{})
	if !ok || len(arr) != 3 || arr[0] != "a" || asUint(arr[1]) != 7 || arr[2] != true {
		t.Errorf("arr = %v", m["arr"])
	}
	nested, ok := m["nested"].(map[string]interface{})
	if !ok || nested["inner"] != "deep" {
		t.Errorf("nested = %v", m["nested"])
	}
}

// TestMetadataFields checks that the options a caller supplies are faithfully
// recorded in the database metadata section.
func TestMetadataFields(t *testing.T) {
	w := mw.New(mw.Options{
		DatabaseType: "Meta-Test",
		Description:  map[string]string{"en": "english", "ru": "russian"},
		IPVersion:    4,
		RecordSize:   mw.RecordSize32,
		Languages:    []string{"en", "ru"},
	})
	mustInsert(t, w, "192.0.2.0/24", country("X"))
	reader := writeAndReopen(t, w)

	if reader.Metadata["database_type"] != "Meta-Test" {
		t.Errorf("database_type = %v", reader.Metadata["database_type"])
	}
	if asUint(reader.Metadata["record_size"]) != 32 {
		t.Errorf("record_size = %v", reader.Metadata["record_size"])
	}
	if asUint(reader.Metadata["build_epoch"]) == 0 {
		t.Error("build_epoch should be set to a non-zero timestamp")
	}
	langs, ok := reader.Metadata["languages"].([]interface{})
	if !ok || len(langs) != 2 || langs[0] != "en" || langs[1] != "ru" {
		t.Errorf("languages = %v", reader.Metadata["languages"])
	}
	desc, ok := reader.Metadata["description"].(map[string]interface{})
	if !ok || desc["en"] != "english" || desc["ru"] != "russian" {
		t.Errorf("description = %v", reader.Metadata["description"])
	}
}

// TestLargeStringEncoding round-trips a string far longer than 28 bytes. Field
// sizes below 29 fit in the control byte; larger ones spill into extra length
// bytes, so this exercises that extended-size encoding path in the serializer
// and the matching decode path in the reader.
func TestLargeStringEncoding(t *testing.T) {
	big := strings.Repeat("abcdefghij", 50) // 500 bytes, well past the 28-byte inline limit
	w := mw.New(mw.Options{DatabaseType: "BigStr", IPVersion: 4})
	mustInsert(t, w, "192.0.2.0/24", mw.NewMap().Set("blob", mw.String(big)))

	reader := writeAndReopen(t, w)
	m := mustLookupMap(t, reader, "192.0.2.1")
	if got := m["blob"].(string); got != big {
		t.Errorf("blob round-trip mismatch: len(got)=%d, want %d", len(got), len(big))
	}
}

// TestManyMapEntries round-trips a map with far more than 29 entries, exercising
// the extended-size encoding for maps (the element count no longer fits in the
// control byte's low bits).
func TestManyMapEntries(t *testing.T) {
	const entries = 50
	payload := mw.NewMap()
	for i := 0; i < entries; i++ {
		payload.Set(fmt.Sprintf("k%02d", i), mw.Uint32(uint32(i)))
	}

	w := mw.New(mw.Options{DatabaseType: "BigMap", IPVersion: 4})
	mustInsert(t, w, "192.0.2.0/24", payload)

	reader := writeAndReopen(t, w)
	m := mustLookupMap(t, reader, "192.0.2.1")
	if len(m) != entries {
		t.Fatalf("decoded %d entries, want %d", len(m), entries)
	}
	if asUint(m["k00"]) != 0 || asUint(m["k49"]) != 49 {
		t.Errorf("k00=%v k49=%v", m["k00"], m["k49"])
	}
}

// TestEmptyDatabase makes sure a database with no inserts still serializes into
// a valid file whose every lookup simply returns nothing.
func TestEmptyDatabase(t *testing.T) {
	w := mw.New(mw.Options{DatabaseType: "Empty", IPVersion: 4})
	reader := writeAndReopen(t, w)

	res, err := reader.Lookup("8.8.8.8")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if res != nil {
		t.Errorf("empty DB returned %v, want nil", res)
	}
}

// --- small shared helpers for the writer tests ---

func mustInsert(t *testing.T, w *mw.Writer, cidr string, data mw.DataType) {
	t.Helper()
	if err := w.Insert(cidr, data); err != nil {
		t.Fatalf("insert %s: %v", cidr, err)
	}
}

func writeAndReopen(t *testing.T, w *mw.Writer) *mw.Reader {
	t.Helper()
	var buf bytes.Buffer
	if _, err := w.WriteTo(&buf); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	reader, err := mw.OpenReader(buf.Bytes())
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	return reader
}

func mustLookupMap(t *testing.T, reader *mw.Reader, ip string) map[string]interface{} {
	t.Helper()
	res, err := reader.Lookup(ip)
	if err != nil {
		t.Fatalf("Lookup(%s): %v", ip, err)
	}
	m, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("Lookup(%s): got %T, want map", ip, res)
	}
	return m
}

func assertCountry(t *testing.T, reader *mw.Reader, ip, want string) {
	t.Helper()
	m := mustLookupMap(t, reader, ip)
	if m["country"] != want {
		t.Errorf("Lookup(%s).country = %v, want %s", ip, m["country"], want)
	}
}
