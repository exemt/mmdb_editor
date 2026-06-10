package mmdbwriter_test

import (
	"testing"

	mw "github.com/exemt/mmdb_editor/mmdbwriter"
)

// TestReadMaxMindTestFile opens a real MaxMind IPv4 fixture (24-bit records) and
// checks that we parse its metadata correctly and can walk the tree to look up
// addresses. It runs on a private copy of the fixture, so it can never disturb
// the shared file on disk.
func TestReadMaxMindTestFile(t *testing.T) {
	data := loadFreshDB(t, "MaxMind-DB-test-ipv4-24.mmdb")

	reader, err := mw.OpenReader(data)
	if err != nil {
		t.Fatalf("opening reader: %v", err)
	}

	if v := asUint(reader.Metadata["ip_version"]); v != 4 {
		t.Errorf("ip_version = %d, want 4", v)
	}
	if v := asUint(reader.Metadata["record_size"]); v != 24 {
		t.Errorf("record_size = %d, want 24", v)
	}
	if v := asUint(reader.Metadata["node_count"]); v == 0 {
		t.Error("node_count = 0, want > 0")
	}
	t.Logf("metadata: type=%v node_count=%d record_size=%d ip_version=%d",
		reader.Metadata["database_type"],
		asUint(reader.Metadata["node_count"]),
		asUint(reader.Metadata["record_size"]),
		asUint(reader.Metadata["ip_version"]))

	// These addresses exist in the fixture; each stores its own "ip" string.
	for _, ip := range []string{"1.1.1.1", "1.1.1.2", "1.1.1.32"} {
		res, err := reader.Lookup(ip)
		if err != nil {
			t.Errorf("lookup %s: %v", ip, err)
			continue
		}
		if res == nil {
			t.Errorf("lookup %s: got nil, want data", ip)
		}
		t.Logf("Lookup(%s) = %v", ip, res)
	}
}

// TestReadGeoIP2CityTestFile opens the richer GeoIP2-City fixture (28-bit
// records, IPv6 tree with deeply nested maps/arrays) and confirms we can decode
// the structured data for several well-known test addresses.
func TestReadGeoIP2CityTestFile(t *testing.T) {
	data := loadFreshDB(t, "GeoIP2-City-Test.mmdb")

	reader, err := mw.OpenReader(data)
	if err != nil {
		t.Fatalf("opening reader: %v", err)
	}

	if got := reader.Metadata["database_type"]; got != "GeoIP2-City" {
		t.Errorf("database_type = %v, want GeoIP2-City", got)
	}
	if v := asUint(reader.Metadata["ip_version"]); v != 6 {
		t.Errorf("ip_version = %d, want 6", v)
	}

	for _, ip := range []string{"2.125.160.216", "81.2.69.142", "81.2.69.144"} {
		res, err := reader.Lookup(ip)
		if err != nil {
			t.Errorf("lookup %s: %v", ip, err)
			continue
		}
		if res == nil {
			t.Errorf("lookup %s: got nil, want data", ip)
			continue
		}
		t.Logf("Lookup(%s) = %s", ip, summarizeMap(res))
	}
}

// TestReadGeoIP2CountryCode digs into the nested structure of the GeoIP2 fixture
// and asserts a concrete value: the ISO country code for two known British test
// addresses. This proves the pointer-following and nested-map decoding are
// correct, not just that *some* data comes back.
func TestReadGeoIP2CountryCode(t *testing.T) {
	data := loadFreshDB(t, "GeoIP2-City-Test.mmdb")
	reader, err := mw.OpenReader(data)
	if err != nil {
		t.Fatalf("opening reader: %v", err)
	}

	for _, ip := range []string{"2.125.160.216", "81.2.69.142"} {
		res, err := reader.Lookup(ip)
		if err != nil {
			t.Fatalf("lookup %s: %v", ip, err)
		}
		m, ok := res.(map[string]interface{})
		if !ok {
			t.Fatalf("lookup %s: result is %T, want map", ip, res)
		}
		ctry, ok := m["country"].(map[string]interface{})
		if !ok {
			t.Fatalf("lookup %s: no nested country map (got %v)", ip, m["country"])
		}
		if iso := ctry["iso_code"]; iso != "GB" {
			t.Errorf("lookup %s: country.iso_code = %v, want GB", ip, iso)
		} else {
			t.Logf("OK: %s -> GB", ip)
		}
	}
}

// TestOpenReaderRejectsGarbage makes sure OpenReader fails cleanly (an error,
// not a panic) when handed bytes that contain no MMDB metadata marker.
func TestOpenReaderRejectsGarbage(t *testing.T) {
	_, err := mw.OpenReader([]byte("this is definitely not an mmdb file"))
	if err == nil {
		t.Fatal("expected an error opening garbage, got nil")
	}
	t.Logf("got expected error: %v", err)
}

// TestLookupInvalidIP checks that Lookup reports an error for a string that is
// not a valid IP address, rather than silently returning nil.
func TestLookupInvalidIP(t *testing.T) {
	data := loadFreshDB(t, "MaxMind-DB-test-ipv4-24.mmdb")
	reader, err := mw.OpenReader(data)
	if err != nil {
		t.Fatalf("opening reader: %v", err)
	}
	if _, err := reader.Lookup("not-an-ip"); err == nil {
		t.Error("expected an error for an invalid IP, got nil")
	}
}
