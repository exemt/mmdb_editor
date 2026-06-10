package mmdbwriter

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net"
)

// Reader provides read access to an MMDB file for testing/verification.
type Reader struct {
	buf        []byte
	nodeCount  uint
	recordSize uint
	ipVersion  uint
	treeSize   uint
	dataStart  uint
	Metadata   map[string]interface{}
}

// OpenReader parses an MMDB file from bytes.
func OpenReader(data []byte) (*Reader, error) {
	r := &Reader{buf: data}
	if err := r.readMetadata(); err != nil {
		return nil, fmt.Errorf("reading metadata: %w", err)
	}
	r.treeSize = r.nodeCount * r.recordSize * 2 / 8
	r.dataStart = r.treeSize + 16
	return r, nil
}

// Lookup finds the data associated with the given IP address.
func (r *Reader) Lookup(ipStr string) (interface{}, error) {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return nil, fmt.Errorf("invalid IP: %s", ipStr)
	}

	var ipBytes []byte
	var bitCount int
	if r.ipVersion == 4 {
		ipBytes = ip.To4()
		if ipBytes == nil {
			return nil, fmt.Errorf("expected IPv4 address")
		}
		bitCount = 32
	} else {
		ipBytes = ip.To16()
		bitCount = 128
	}

	nodeNum := uint(0)
	for i := 0; i < bitCount; i++ {
		if nodeNum >= r.nodeCount {
			break
		}
		byteIdx := i / 8
		bitIdx := 7 - (i % 8)
		bit := (ipBytes[byteIdx] >> bitIdx) & 1

		var record uint
		if bit == 0 {
			record = r.readLeft(nodeNum)
		} else {
			record = r.readRight(nodeNum)
		}

		if record == r.nodeCount {
			return nil, nil
		} else if record > r.nodeCount {
			offset := record - r.nodeCount - 16
			val, _, err := r.decodeData(r.dataStart + offset)
			return val, err
		}
		nodeNum = record
	}

	return nil, nil
}

// readLeft returns the left record (the "bit is 0" branch) of the given node.
// The bit layout depends on record_size; for 28-bit records the high nibble of
// the shared middle byte belongs to the left record.
func (r *Reader) readLeft(nodeNum uint) uint {
	offset := nodeNum * r.recordSize * 2 / 8
	switch r.recordSize {
	case 24:
		return uint(r.buf[offset])<<16 | uint(r.buf[offset+1])<<8 | uint(r.buf[offset+2])
	case 28:
		return uint(r.buf[offset+3]>>4)<<24 |
			uint(r.buf[offset])<<16 | uint(r.buf[offset+1])<<8 | uint(r.buf[offset+2])
	case 32:
		return uint(binary.BigEndian.Uint32(r.buf[offset:]))
	}
	return 0
}

// readRight returns the right record (the "bit is 1" branch) of the given node.
// For 28-bit records the low nibble of the shared middle byte belongs to it.
func (r *Reader) readRight(nodeNum uint) uint {
	offset := nodeNum * r.recordSize * 2 / 8
	switch r.recordSize {
	case 24:
		base := offset + 3
		return uint(r.buf[base])<<16 | uint(r.buf[base+1])<<8 | uint(r.buf[base+2])
	case 28:
		return uint(r.buf[offset+3]&0x0F)<<24 |
			uint(r.buf[offset+4])<<16 | uint(r.buf[offset+5])<<8 | uint(r.buf[offset+6])
	case 32:
		return uint(binary.BigEndian.Uint32(r.buf[offset+4:]))
	}
	return 0
}

// readMetadata locates the metadata section (which lives after the last
// occurrence of the MaxMind marker), decodes it, and caches the fields the
// reader needs to walk the tree (node_count, record_size, ip_version).
func (r *Reader) readMetadata() error {
	marker := []byte("\xab\xcd\xefMaxMind.com")
	idx := bytes.LastIndex(r.buf, marker)
	if idx == -1 {
		return errors.New("metadata marker not found")
	}
	metaStart := uint(idx + len(marker))
	// When parsing metadata, pointers are relative to the metadata section start.
	r.dataStart = metaStart
	val, _, err := r.decodeData(metaStart)
	if err != nil {
		return err
	}
	meta, ok := val.(map[string]interface{})
	if !ok {
		return errors.New("metadata is not a map")
	}
	r.Metadata = meta

	if nc, ok := meta["node_count"]; ok {
		r.nodeCount = toUint(nc)
	}
	if rs, ok := meta["record_size"]; ok {
		r.recordSize = toUint(rs)
	}
	if iv, ok := meta["ip_version"]; ok {
		r.ipVersion = toUint(iv)
	}
	return nil
}

// toUint coerces any of the integer/float types a decoded metadata value might
// take into a plain uint.
func toUint(v interface{}) uint {
	switch n := v.(type) {
	case uint64:
		return uint(n)
	case uint32:
		return uint(n)
	case uint16:
		return uint(n)
	case int:
		return uint(n)
	case float64:
		return uint(n)
	}
	return 0
}

// decodeData decodes an MMDB data value at the given byte offset.
// Returns (value, bytesConsumed, error).
func (r *Reader) decodeData(offset uint) (interface{}, uint, error) {
	if offset >= uint(len(r.buf)) {
		return nil, 0, fmt.Errorf("offset %d beyond buffer length %d", offset, len(r.buf))
	}

	startOffset := offset
	ctrlByte := r.buf[offset]
	offset++

	typeNum := uint(ctrlByte >> 5)

	// Pointer type (type 1 encoded as top bits = 001)
	if typeNum == 1 {
		ptrVal, bytesUsed := r.decodePointer(ctrlByte, offset)
		offset += bytesUsed
		resolvedOffset := r.resolvePointerOffset(ptrVal)
		val, _, err := r.decodeData(resolvedOffset)
		return val, offset - startOffset, err
	}

	// Extended type (typeNum == 0 means look at next byte)
	if typeNum == 0 {
		typeNum = uint(r.buf[offset]) + 7
		offset++
	}

	// Decode size from lower 5 bits of control byte.
	size := uint(ctrlByte & 0x1F)
	if size == 29 {
		size = 29 + uint(r.buf[offset])
		offset++
	} else if size == 30 {
		size = 285 + uint(r.buf[offset])<<8 + uint(r.buf[offset+1])
		offset += 2
	} else if size == 31 {
		size = 65821 + uint(r.buf[offset])<<16 + uint(r.buf[offset+1])<<8 + uint(r.buf[offset+2])
		offset += 3
	}

	var val interface{}

	switch typeNum {
	case typeString:
		val = string(r.buf[offset : offset+size])
		offset += size

	case typeFloat64:
		bits := binary.BigEndian.Uint64(r.buf[offset:])
		val = math.Float64frombits(bits)
		offset += 8

	case typeBytes:
		b := make([]byte, size)
		copy(b, r.buf[offset:offset+size])
		val = b
		offset += size

	case typeUint16, typeUint32, typeUint64:
		val = r.decodeUintN(offset, size)
		offset += size

	case typeUint128:
		var u [16]byte
		copy(u[16-size:], r.buf[offset:offset+size])
		val = u
		offset += size

	case typeInt32:
		var v int32
		switch size {
		case 0:
			v = 0
		case 1:
			v = int32(int8(r.buf[offset]))
		case 2:
			v = int32(int16(binary.BigEndian.Uint16(r.buf[offset:])))
		case 3:
			u := uint32(r.buf[offset])<<16 | uint32(r.buf[offset+1])<<8 | uint32(r.buf[offset+2])
			if u&0x800000 != 0 {
				u |= 0xFF000000
			}
			v = int32(u)
		case 4:
			v = int32(binary.BigEndian.Uint32(r.buf[offset:]))
		}
		val = v
		offset += size

	case typeFloat32:
		bits := binary.BigEndian.Uint32(r.buf[offset:])
		val = float64(math.Float32frombits(bits))
		offset += 4

	case typeBool:
		val = size != 0

	case typeMap:
		m := make(map[string]interface{}, size)
		for i := uint(0); i < size; i++ {
			keyVal, keyBytes, err := r.decodeData(offset)
			if err != nil {
				return nil, 0, fmt.Errorf("map key %d: %w", i, err)
			}
			offset += keyBytes
			key, _ := keyVal.(string)

			valVal, valBytes, err := r.decodeData(offset)
			if err != nil {
				return nil, 0, fmt.Errorf("map val for key %q: %w", key, err)
			}
			offset += valBytes
			m[key] = valVal
		}
		val = m

	case typeArray:
		arr := make([]interface{}, 0, size)
		for i := uint(0); i < size; i++ {
			elem, elemBytes, err := r.decodeData(offset)
			if err != nil {
				return nil, 0, fmt.Errorf("array[%d]: %w", i, err)
			}
			offset += elemBytes
			arr = append(arr, elem)
		}
		val = arr

	default:
		return nil, 0, fmt.Errorf("unknown type %d at offset %d", typeNum, startOffset)
	}

	return val, offset - startOffset, nil
}

// resolvePointerOffset turns a pointer value into an absolute offset into the
// buffer, relative to the start of the section currently being decoded.
func (r *Reader) resolvePointerOffset(ptr uint) uint {
	return r.dataStart + ptr
}

// decodePointer decodes an MMDB pointer. It returns the target offset (within
// the section) and how many payload bytes the pointer occupied. The two size
// bits in the control byte select one of four pointer encodings, each with a
// different bias added to the stored value.
func (r *Reader) decodePointer(ctrlByte byte, offset uint) (uint, uint) {
	ptrSize := uint((ctrlByte >> 3) & 0x03)
	switch ptrSize {
	case 0:
		val := uint(ctrlByte&0x07)<<8 | uint(r.buf[offset])
		return val, 1
	case 1:
		val := uint(ctrlByte&0x07)<<16 | uint(r.buf[offset])<<8 | uint(r.buf[offset+1]) + 2048
		return val, 2
	case 2:
		val := uint(ctrlByte&0x07)<<24 | uint(r.buf[offset])<<16 | uint(r.buf[offset+1])<<8 | uint(r.buf[offset+2]) + 526336
		return val, 3
	case 3:
		val := uint(binary.BigEndian.Uint32(r.buf[offset:]))
		return val, 4
	}
	return 0, 0
}

// decodeUintN reads a big-endian unsigned integer of the given byte width.
// MMDB stores integers without leading zero bytes, so size can be anything
// from 0 (the value 0) up to the type's natural width.
func (r *Reader) decodeUintN(offset, size uint) uint64 {
	var val uint64
	for i := uint(0); i < size; i++ {
		val = val<<8 | uint64(r.buf[offset+i])
	}
	return val
}
