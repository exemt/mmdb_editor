package mmdbwriter

import (
	"fmt"
	"math"
	"sort"
)

// MMDB data types as defined in the spec.
const (
	typePointer    = 1
	typeString     = 2
	typeFloat64    = 3
	typeBytes      = 4
	typeUint16     = 5
	typeUint32     = 6
	typeMap        = 7
	typeInt32      = 8
	typeUint64     = 9
	typeUint128    = 10
	typeArray      = 11
	typeFloat32    = 14
	typeBool       = 15
)

// DataType is the interface that all MMDB data values implement.
type DataType interface {
	mmdbType() uint
	encode(buf *encodeBuffer) error
}

// Map represents an MMDB map (ordered key-value pairs).
type Map struct {
	entries []mapEntry
}

type mapEntry struct {
	key   string
	value DataType
}

// NewMap creates an empty MMDB map. Build it up fluently with Set.
func NewMap() *Map {
	return &Map{}
}

// Set assigns value to key, overwriting any existing value for that key, and
// returns the map so calls can be chained:
//
//	NewMap().Set("country", String("US")).Set("city", String("NYC"))
//
// Insertion order does not affect equality: maps are encoded with keys in
// sorted order (canonical form), so two maps with the same key/value pairs
// are equal for range merging and data deduplication no matter in which
// order Set was called.
func (m *Map) Set(key string, value DataType) *Map {
	for i, e := range m.entries {
		if e.key == key {
			m.entries[i].value = value
			return m
		}
	}
	m.entries = append(m.entries, mapEntry{key: key, value: value})
	return m
}

// Get returns the value stored under key and whether it was present. It lets
// callers inspect a map they built without re-walking their own input.
func (m *Map) Get(key string) (DataType, bool) {
	for _, e := range m.entries {
		if e.key == key {
			return e.value, true
		}
	}
	return nil, false
}

// Len returns the number of key-value pairs in the map.
func (m *Map) Len() int { return len(m.entries) }

func (m *Map) mmdbType() uint { return typeMap }

// encode writes the map in canonical form: keys sorted lexicographically.
// Canonical encoding makes byte-level equality match semantic equality, which
// range merging and data deduplication rely on.
func (m *Map) encode(buf *encodeBuffer) error {
	entries := make([]mapEntry, len(m.entries))
	copy(entries, m.entries)
	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })

	buf.writeTypeHeader(typeMap, uint(len(entries)))
	for _, e := range entries {
		String(e.key).encode(buf)
		if err := e.value.encode(buf); err != nil {
			return fmt.Errorf("encoding key %q: %w", e.key, err)
		}
	}
	return nil
}

// String is an MMDB UTF-8 string.
type String string

func (s String) mmdbType() uint { return typeString }
func (s String) encode(buf *encodeBuffer) error {
	buf.writeTypeHeader(typeString, uint(len(s)))
	buf.Write([]byte(s))
	return nil
}

// Bytes is an MMDB byte slice.
type Bytes []byte

func (b Bytes) mmdbType() uint { return typeBytes }
func (b Bytes) encode(buf *encodeBuffer) error {
	buf.writeTypeHeader(typeBytes, uint(len(b)))
	buf.Write(b)
	return nil
}

// Uint16 is an MMDB uint16.
type Uint16 uint16

func (u Uint16) mmdbType() uint { return typeUint16 }

// encode writes the value using the minimum number of bytes: 0 bytes for the
// value 0, 1 byte for values that fit in a byte, otherwise 2. MMDB integers are
// stored big-endian with leading zero bytes trimmed.
func (u Uint16) encode(buf *encodeBuffer) error {
	size := uint(2)
	if u < 256 {
		size = 1
	}
	if u == 0 {
		size = 0
	}
	buf.writeTypeHeader(typeUint16, size)
	switch size {
	case 2:
		buf.Write([]byte{byte(u >> 8), byte(u)})
	case 1:
		buf.Write([]byte{byte(u)})
	}
	return nil
}

// Uint32 is an MMDB uint32.
type Uint32 uint32

func (u Uint32) mmdbType() uint { return typeUint32 }

// encode writes the value big-endian using only as many bytes as needed (0..4),
// trimming leading zero bytes per the MMDB integer encoding.
func (u Uint32) encode(buf *encodeBuffer) error {
	v := uint32(u)
	size := uint(0)
	for s := uint(4); s > 0; s-- {
		if v>>(8*(s-1)) != 0 {
			size = s
			break
		}
	}
	buf.writeTypeHeader(typeUint32, size)
	for i := size; i > 0; i-- {
		buf.WriteByte(byte(v >> (8 * (i - 1))))
	}
	return nil
}

// Uint64 is an MMDB uint64.
type Uint64 uint64

func (u Uint64) mmdbType() uint { return typeUint64 }

// encode writes the value big-endian using only as many bytes as needed (0..8),
// trimming leading zero bytes per the MMDB integer encoding.
func (u Uint64) encode(buf *encodeBuffer) error {
	v := uint64(u)
	size := uint(0)
	for s := uint(8); s > 0; s-- {
		if v>>(8*(s-1)) != 0 {
			size = s
			break
		}
	}
	buf.writeTypeHeader(typeUint64, size)
	for i := size; i > 0; i-- {
		buf.WriteByte(byte(v >> (8 * (i - 1))))
	}
	return nil
}

// Uint128 is an MMDB 128-bit unsigned integer stored as [16]byte (big-endian).
type Uint128 [16]byte

func (u Uint128) mmdbType() uint { return typeUint128 }

// encode writes the 128-bit value big-endian with leading zero bytes trimmed
// (0..16 bytes). At least one byte is kept unless the value is exactly zero.
func (u Uint128) encode(buf *encodeBuffer) error {
	start := 0
	for start < 15 && u[start] == 0 {
		start++
	}
	size := uint(16 - start)
	buf.writeTypeHeader(typeUint128, size)
	buf.Write(u[start:])
	return nil
}

// Int32 is an MMDB signed 32-bit integer.
type Int32 int32

func (i Int32) mmdbType() uint { return typeInt32 }
func (i Int32) encode(buf *encodeBuffer) error {
	v := uint32(i)
	buf.writeTypeHeader(typeInt32, 4)
	buf.Write([]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
	return nil
}

// Float32 is an MMDB 32-bit float.
type Float32 float32

func (f Float32) mmdbType() uint { return typeFloat32 }
func (f Float32) encode(buf *encodeBuffer) error {
	buf.writeTypeHeader(typeFloat32, 4)
	bits := math.Float32bits(float32(f))
	buf.Write([]byte{byte(bits >> 24), byte(bits >> 16), byte(bits >> 8), byte(bits)})
	return nil
}

// Float64 is an MMDB 64-bit float (double).
type Float64 float64

func (f Float64) mmdbType() uint { return typeFloat64 }
func (f Float64) encode(buf *encodeBuffer) error {
	buf.writeTypeHeader(typeFloat64, 8)
	bits := math.Float64bits(float64(f))
	for shift := 56; shift >= 0; shift -= 8 {
		buf.WriteByte(byte(bits >> shift))
	}
	return nil
}

// Bool is an MMDB boolean.
type Bool bool

func (b Bool) mmdbType() uint { return typeBool }
func (b Bool) encode(buf *encodeBuffer) error {
	size := uint(0)
	if b {
		size = 1
	}
	buf.writeTypeHeader(typeBool, size)
	return nil
}

// Array is an MMDB array.
type Array []DataType

func (a Array) mmdbType() uint { return typeArray }
func (a Array) encode(buf *encodeBuffer) error {
	buf.writeTypeHeader(typeArray, uint(len(a)))
	for i, v := range a {
		if err := v.encode(buf); err != nil {
			return fmt.Errorf("encoding array[%d]: %w", i, err)
		}
	}
	return nil
}
