package mmdbwriter

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"time"
)

// Metadata separator as defined in the MMDB spec.
var metadataMarker = []byte("\xab\xcd\xefMaxMind.com")

// RecordSize defines how many bits each tree record occupies.
// Valid values: 24, 28, 32.
type RecordSize int

const (
	RecordSize24 RecordSize = 24
	RecordSize28 RecordSize = 28
	RecordSize32 RecordSize = 32
)

// Options configures the MMDB writer.
type Options struct {
	DatabaseType string
	Description  map[string]string // lang -> description
	IPVersion    int               // 4 or 6
	RecordSize   RecordSize
	Languages    []string
	BuildEpoch   time.Time
}

// Writer builds and writes an MMDB file.
type Writer struct {
	tree *Tree
	opts Options
}

// New creates a new Writer with the given options.
func New(opts Options) *Writer {
	if opts.RecordSize == 0 {
		opts.RecordSize = RecordSize28
	}
	if opts.IPVersion == 0 {
		opts.IPVersion = 4
	}
	if opts.BuildEpoch.IsZero() {
		opts.BuildEpoch = time.Now()
	}
	if opts.Description == nil {
		opts.Description = map[string]string{"en": opts.DatabaseType}
	}

	return &Writer{
		tree: NewTree(opts.IPVersion),
		opts: opts,
	}
}

// Insert adds a CIDR network with associated data. Overlapping or nested
// networks follow last-insert-wins: inserting a network replaces everything
// previously stored inside it, and inserting inside a larger network splits
// it — the rest of the larger network keeps its original data.
func (w *Writer) Insert(cidr string, data DataType) error {
	return w.tree.InsertCIDR(cidr, data)
}

// AddRange inserts an inclusive IP range [start, end] with associated data.
// The range is decomposed into the minimal set of CIDR blocks internally.
func (w *Writer) AddRange(start, end net.IP, data DataType) error {
	return w.tree.InsertRange(start, end, data)
}

// WriteTo writes the complete MMDB binary to the given writer.
func (w *Writer) WriteTo(out io.Writer) (int64, error) {
	nodeCount := w.tree.countNodes()
	recordSizeBits := int(w.opts.RecordSize)
	nodeByteSize := recordSizeBits * 2 / 8 // bytes per node

	// Phase 1: serialize all unique data records and build offset map.
	dataSection, nodeDataOffsets := w.buildDataSection(nodeCount)

	// Phase 2: serialize the tree section.
	treeBytes := w.buildTreeSection(nodeCount, nodeByteSize, nodeDataOffsets)

	// Data section separator: 16 null bytes.
	separator := make([]byte, 16)

	// Phase 3: build metadata.
	metaBytes := w.buildMetadata(nodeCount)

	// Write all sections.
	var total int64
	sections := [][]byte{treeBytes, separator, dataSection, metadataMarker, metaBytes}
	for _, section := range sections {
		n, err := out.Write(section)
		total += int64(n)
		if err != nil {
			return total, err
		}
	}

	return total, nil
}

// buildDataSection serializes all data records and returns the data section bytes
// plus a mapping from node pointer -> offset in data section.
func (w *Writer) buildDataSection(nodeCount int) ([]byte, map[*node]uint) {
	offsets := make(map[*node]uint)
	cache := &dataCache{}
	buf := &encodeBuffer{}

	var walk func(n *node)
	walk = func(n *node) {
		if n == nil {
			return
		}
		if n.data != nil {
			// Encode the data to a temp buffer for dedup check.
			tmp := &encodeBuffer{}
			n.data.encode(tmp)
			encoded := tmp.Bytes()

			offset, found := cache.getOrInsert(encoded, uint(buf.Len()))
			offsets[n] = offset
			if !found {
				buf.Write(encoded)
			}
		}
		walk(n.left)
		walk(n.right)
	}
	walk(w.tree.root)

	return buf.Bytes(), offsets
}

// buildTreeSection serializes the binary search tree.
func (w *Writer) buildTreeSection(nodeCount, nodeByteSize int, dataOffsets map[*node]uint) []byte {
	// Assign sequential IDs to all nodes via BFS.
	nodeIDs := make(map[*node]uint)
	queue := []*node{w.tree.root}
	nodeIDs[w.tree.root] = 0
	id := uint(1)
	for i := 0; i < len(queue); i++ {
		n := queue[i]
		if n.left != nil {
			nodeIDs[n.left] = id
			id++
			queue = append(queue, n.left)
		}
		if n.right != nil {
			nodeIDs[n.right] = id
			id++
			queue = append(queue, n.right)
		}
	}

	totalNodes := uint(len(queue))
	buf := make([]byte, totalNodes*uint(nodeByteSize))
	recordSize := int(w.opts.RecordSize)

	for _, n := range queue {
		nodeID := nodeIDs[n]
		leftRecord := w.resolveRecord(n.left, nodeIDs, totalNodes, dataOffsets)
		rightRecord := w.resolveRecord(n.right, nodeIDs, totalNodes, dataOffsets)
		offset := int(nodeID) * nodeByteSize

		switch recordSize {
		case 24:
			buf[offset] = byte(leftRecord >> 16)
			buf[offset+1] = byte(leftRecord >> 8)
			buf[offset+2] = byte(leftRecord)
			buf[offset+3] = byte(rightRecord >> 16)
			buf[offset+4] = byte(rightRecord >> 8)
			buf[offset+5] = byte(rightRecord)
		case 28:
			buf[offset] = byte(leftRecord >> 16)
			buf[offset+1] = byte(leftRecord >> 8)
			buf[offset+2] = byte(leftRecord)
			middle := byte(((leftRecord >> 24) & 0x0F) << 4)
			middle |= byte((rightRecord >> 24) & 0x0F)
			buf[offset+3] = middle
			buf[offset+4] = byte(rightRecord >> 16)
			buf[offset+5] = byte(rightRecord >> 8)
			buf[offset+6] = byte(rightRecord)
		case 32:
			binary.BigEndian.PutUint32(buf[offset:], uint32(leftRecord))
			binary.BigEndian.PutUint32(buf[offset+4:], uint32(rightRecord))
		}
	}

	return buf
}

// resolveRecord returns the record value for a child node pointer.
// - If child is nil -> points to nodeCount (empty/no data marker).
// - If child is a tree node -> points to that node's ID.
// - If child has data -> points to nodeCount + 16 + dataOffset.
func (w *Writer) resolveRecord(child *node, nodeIDs map[*node]uint, totalNodes uint, dataOffsets map[*node]uint) uint {
	if child == nil {
		return totalNodes // "no data" sentinel
	}
	if child.data != nil && child.left == nil && child.right == nil {
		// Leaf node — point directly to data.
		offset, ok := dataOffsets[child]
		if ok {
			return totalNodes + 16 + offset
		}
	}
	if id, ok := nodeIDs[child]; ok {
		return id
	}
	return totalNodes
}

// buildMetadata creates the metadata section.
func (w *Writer) buildMetadata(nodeCount int) []byte {
	desc := NewMap()
	for lang, text := range w.opts.Description {
		desc.Set(lang, String(text))
	}

	langs := Array{}
	for _, l := range w.opts.Languages {
		langs = append(langs, String(l))
	}

	meta := NewMap()
	meta.Set("binary_format_major_version", Uint16(2))
	meta.Set("binary_format_minor_version", Uint16(0))
	meta.Set("build_epoch", Uint64(uint64(w.opts.BuildEpoch.Unix())))
	meta.Set("database_type", String(w.opts.DatabaseType))
	meta.Set("description", desc)
	meta.Set("ip_version", Uint16(uint16(w.opts.IPVersion)))
	meta.Set("languages", langs)
	meta.Set("node_count", Uint32(uint32(nodeCount)))
	meta.Set("record_size", Uint16(uint16(w.opts.RecordSize)))

	buf := &encodeBuffer{}
	if err := meta.encode(buf); err != nil {
		panic(fmt.Sprintf("encoding metadata: %v", err))
	}
	return buf.Bytes()
}
