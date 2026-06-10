package mmdbwriter_test

import (
	"bytes"
	"fmt"

	mw "github.com/exemt/mmdb_editor/mmdbwriter"
)

// Example shows the everyday flow: create a writer, insert a few networks with
// geo data, and serialize to an io.Writer (here an in-memory buffer). It doubles
// as runnable documentation for new users of the library.
func Example() {
	w := mw.New(mw.Options{
		DatabaseType: "My-Custom-GeoIP",
		Description:  map[string]string{"en": "Custom GeoIP database"},
		IPVersion:    4,
		RecordSize:   mw.RecordSize28,
		Languages:    []string{"en", "ru"},
	})

	w.Insert("1.0.0.0/24", mw.NewMap().
		Set("country", mw.String("AU")).
		Set("city", mw.String("Sydney")).
		Set("latitude", mw.Float64(-33.8688)).
		Set("longitude", mw.Float64(151.2093)))

	w.Insert("8.8.8.0/24", mw.NewMap().
		Set("country", mw.String("US")).
		Set("city", mw.String("Mountain View")))

	w.Insert("192.168.0.0/16", mw.NewMap().
		Set("country", mw.String("PRIVATE")))

	var buf bytes.Buffer
	if _, err := w.WriteTo(&buf); err != nil {
		panic(err)
	}

	// Read it back and look up an address.
	reader, err := mw.OpenReader(buf.Bytes())
	if err != nil {
		panic(err)
	}
	res, _ := reader.Lookup("8.8.8.8")
	m := res.(map[string]interface{})
	fmt.Println(m["country"], m["city"])

	// Output: US Mountain View
}
