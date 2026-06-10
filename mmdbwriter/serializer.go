package mmdbwriter

import "bytes"

// encodeBuffer wraps bytes.Buffer and provides helpers for MMDB binary encoding.
type encodeBuffer struct {
	bytes.Buffer
}

// writeTypeHeader writes the control byte(s) for an MMDB data field.
// typeNum is the MMDB type ID, size is the payload size or element count.
func (buf *encodeBuffer) writeTypeHeader(typeNum uint, size uint) {
	if typeNum < 8 {
		// Types 1-7 are encoded in the top 3 bits of the first byte.
		if size < 29 {
			buf.WriteByte(byte(typeNum<<5) | byte(size))
		} else if size < 29+256 {
			buf.WriteByte(byte(typeNum<<5) | 29)
			buf.WriteByte(byte(size - 29))
		} else if size < 29+256+65536 {
			adjusted := size - 29 - 256
			buf.WriteByte(byte(typeNum<<5) | 30)
			buf.WriteByte(byte(adjusted >> 8))
			buf.WriteByte(byte(adjusted))
		} else {
			adjusted := size - 29 - 256 - 65536
			buf.WriteByte(byte(typeNum<<5) | 31)
			buf.WriteByte(byte(adjusted >> 16))
			buf.WriteByte(byte(adjusted >> 8))
			buf.WriteByte(byte(adjusted))
		}
	} else {
		// Extended types (>= 8) use a 0 in the top 3 bits and an extra byte.
		if size < 29 {
			buf.WriteByte(byte(size))
		} else if size < 29+256 {
			buf.WriteByte(29)
			buf.WriteByte(byte(size - 29))
		} else if size < 29+256+65536 {
			adjusted := size - 29 - 256
			buf.WriteByte(30)
			buf.WriteByte(byte(adjusted >> 8))
			buf.WriteByte(byte(adjusted))
		} else {
			adjusted := size - 29 - 256 - 65536
			buf.WriteByte(31)
			buf.WriteByte(byte(adjusted >> 16))
			buf.WriteByte(byte(adjusted >> 8))
			buf.WriteByte(byte(adjusted))
		}
		buf.WriteByte(byte(typeNum - 7))
	}
}

// writePointer writes a pointer to an offset in the data section.
func (buf *encodeBuffer) writePointer(offset uint) {
	switch {
	case offset < 2048:
		// 2-byte pointer: top 3 bits = 001, 11 bits of offset
		buf.WriteByte(byte(0b001_00000 | (offset >> 8)))
		buf.WriteByte(byte(offset))
	case offset < 526336:
		// 3-byte pointer: top 3 bits = 010, 19 bits of offset
		adjusted := offset - 2048
		buf.WriteByte(byte(0b010_00000 | (adjusted >> 16)))
		buf.WriteByte(byte(adjusted >> 8))
		buf.WriteByte(byte(adjusted))
	case offset < 526336+8388608:
		// 4-byte pointer: top 3 bits = 011, 27 bits of offset
		adjusted := offset - 526336
		buf.WriteByte(byte(0b011_00000))
		buf.WriteByte(byte(adjusted >> 16))
		buf.WriteByte(byte(adjusted >> 8))
		buf.WriteByte(byte(adjusted))
	default:
		// 5-byte pointer: top 5 bits = 11100, 32 bits of offset
		buf.WriteByte(0b111_00_000)
		buf.WriteByte(byte(offset >> 24))
		buf.WriteByte(byte(offset >> 16))
		buf.WriteByte(byte(offset >> 8))
		buf.WriteByte(byte(offset))
	}
}

// dataCache deduplicates identical data records, mapping each distinct encoded
// payload to the offset where it was first written. Using the encoded bytes as
// a map key makes lookups O(1) amortized, so deduplicating a database with many
// records stays linear overall instead of quadratic.
type dataCache struct {
	offsets map[string]uint
}

// getOrInsert returns the existing offset for encoded (found == true) or records
// currentOffset as its offset and returns it (found == false).
func (c *dataCache) getOrInsert(encoded []byte, currentOffset uint) (offset uint, found bool) {
	if c.offsets == nil {
		c.offsets = make(map[string]uint)
	}
	key := string(encoded)
	if off, ok := c.offsets[key]; ok {
		return off, true
	}
	c.offsets[key] = currentOffset
	return currentOffset, false
}
