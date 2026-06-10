package mmdbwriter

import (
	"bytes"
	"container/heap"
	"fmt"
	"io"
	"net"
	"sort"
)

// Range is an inclusive IP range [Start, End] with associated data.
type Range struct {
	Start net.IP
	End   net.IP
	Data  DataType
}

// ipRange is the internal normalized representation (fixed-width byte slices).
type ipRange struct {
	start []byte
	end   []byte
	data  DataType
}

// RangeSet maintains a sorted, non-overlapping set of IP ranges with data.
// It is the editable source of truth: insert/delete/merge/subtract operate
// here, and the result can be serialized into an .mmdb file.
type RangeSet struct {
	ipVer  int
	ranges []ipRange
}

// NewRangeSet creates an empty set for the given IP version (4 or 6).
func NewRangeSet(ipVersion int) *RangeSet {
	if ipVersion != 4 && ipVersion != 6 {
		panic("ipVersion must be 4 or 6")
	}
	return &RangeSet{ipVer: ipVersion}
}

// Len returns the number of normalized ranges currently stored.
func (rs *RangeSet) Len() int { return len(rs.ranges) }

// Ranges returns a copy of the current ranges, sorted by start address.
func (rs *RangeSet) Ranges() []Range {
	out := make([]Range, len(rs.ranges))
	for i, r := range rs.ranges {
		out[i] = Range{
			Start: append(net.IP(nil), r.start...),
			End:   append(net.IP(nil), r.end...),
			Data:  r.data,
		}
	}
	return out
}

// Validate checks the set's defining invariant: ranges are ordered by start
// address, every range is well-formed (start <= end), and no two ranges overlap.
// Because no two ranges overlap, every IP address belongs to at most one range —
// i.e. to exactly one object/country. Insert, Delete and Carve all preserve this
// automatically, so Validate is a cheap safety net for tests or after manual
// experimentation. It returns an error describing the first violation, or nil.
func (rs *RangeSet) Validate() error {
	for i, r := range rs.ranges {
		if bytes.Compare(r.start, r.end) > 0 {
			return fmt.Errorf("range %d is malformed: start %s is after end %s",
				i, net.IP(r.start), net.IP(r.end))
		}
		if i == 0 {
			continue
		}
		prev := rs.ranges[i-1]
		if bytes.Compare(prev.start, r.start) > 0 {
			return fmt.Errorf("ranges out of order at index %d: %s comes before %s",
				i, net.IP(prev.start), net.IP(r.start))
		}
		// Overlap means the previous range's end reaches into this one's start.
		if bytes.Compare(prev.end, r.start) >= 0 {
			return fmt.Errorf("address %s is owned by two ranges: [%s-%s] and [%s-%s]",
				net.IP(r.start), net.IP(prev.start), net.IP(prev.end), net.IP(r.start), net.IP(r.end))
		}
	}
	return nil
}

// Conflict describes one contested span discovered during an insert: a piece
// of address space that two different data payloads claimed. Kept is the data
// that owns the span in the resulting set; Lost is the data that was displaced
// (Insert) or rejected (InsertFillGaps). The pieces let callers audit exactly
// what an import changed — or build an undo log.
type Conflict struct {
	Start net.IP
	End   net.IP
	Kept  DataType
	Lost  DataType
}

// Insert adds a batch of ranges to the set in one shot. Always pass a slice,
// even for a single range — that keeps the call site uniform whether you are
// importing one row or a whole country feed.
//
// Conflicts are resolved with "last insert wins": within the batch, ranges that
// appear later override earlier ones, and the whole batch overrides whatever was
// already in the set. After painting, neighbouring ranges that carry identical
// data are merged. This single rule produces all of the behaviours you would
// expect from a geo feed:
//
//   - a range fully inside an existing one with the same data   -> no change;
//   - a range that overlaps or touches one with the same data   -> they grow
//     into a single, larger range (extend);
//   - a big range covering several smaller ones of the same data -> it absorbs
//     them into one range;
//   - a range overlapping one with different data                -> the newer
//     range wins on the overlap and the old one is carved around it (overwrite).
//
// Overwrites are not silent: Insert returns the list of spans where previously
// stored data was replaced by different incoming data (Kept = new, Lost = old).
// An empty list means the batch did not destroy anything.
//
// The set is always left sorted and non-overlapping, which is what guarantees
// exclusive ownership: assigning an address range to one country removes that
// same space from every other country, so each address belongs to exactly one
// object. The operation runs in O(n log n) over (existing + batch) ranges, so
// it scales to millions of rows.
func (rs *RangeSet) Insert(ranges []Range) ([]Conflict, error) {
	if len(ranges) == 0 {
		return nil, nil
	}
	batch, err := rs.normalizeBatch(ranges)
	if err != nil {
		return nil, err
	}

	// Existing ranges keep the lowest priorities (they were here first), then
	// the batch is layered on top in call order so later entries win.
	items := make([]painted, 0, len(rs.ranges)+len(batch))
	prio := 0
	for _, ex := range rs.ranges {
		items = append(items, painted{start: ex.start, end: ex.end, data: ex.data, prio: prio})
		prio++
	}
	for _, r := range batch {
		items = append(items, painted{start: r.start, end: r.end, data: r.data, prio: prio})
		prio++
	}

	before := rs.ranges
	rs.ranges = paintAndMerge(items)
	return ownershipDiff(before, rs.ranges), nil
}

// InsertFillGaps adds a batch of ranges but only paints address space that is
// not yet covered: existing data always wins, the batch fills the holes. Within
// the batch itself, later entries still override earlier ones (same rule as
// Insert), but the whole batch sits below everything already in the set.
//
// This is the safe way to layer a less-trusted feed under existing data — e.g.
// merging a public dataset into a set that contains manual corrections.
//
// The returned conflicts list the spans where the batch was rejected because
// the space was already taken (Kept = existing data that stayed, Lost = the
// requested data that was not applied). An empty list means the whole batch
// landed in gaps.
func (rs *RangeSet) InsertFillGaps(ranges []Range) ([]Conflict, error) {
	if len(ranges) == 0 {
		return nil, nil
	}
	batch, err := rs.normalizeBatch(ranges)
	if err != nil {
		return nil, err
	}

	// The batch takes the lowest priorities, existing ranges sit on top.
	items := make([]painted, 0, len(rs.ranges)+len(batch))
	batchOnly := make([]painted, 0, len(batch))
	prio := 0
	for _, r := range batch {
		p := painted{start: r.start, end: r.end, data: r.data, prio: prio}
		items = append(items, p)
		batchOnly = append(batchOnly, p)
		prio++
	}
	for _, ex := range rs.ranges {
		items = append(items, painted{start: ex.start, end: ex.end, data: ex.data, prio: prio})
		prio++
	}

	// The net effect the batch alone would have had (later entries win), used
	// as the baseline to report which requested pieces did not make it.
	requested := paintAndMerge(batchOnly)
	rs.ranges = paintAndMerge(items)
	return ownershipDiff(requested, rs.ranges), nil
}

// normalizeBatch validates a batch and converts it to the internal fixed-width
// representation. The set is untouched if any entry is invalid.
func (rs *RangeSet) normalizeBatch(ranges []Range) ([]ipRange, error) {
	out := make([]ipRange, 0, len(ranges))
	for _, r := range ranges {
		s, e, err := rs.normalizePair(r.Start, r.End)
		if err != nil {
			return nil, err
		}
		if r.Data == nil {
			return nil, fmt.Errorf("range %v-%v has nil data", r.Start, r.End)
		}
		out = append(out, ipRange{start: s, end: e, data: r.Data})
	}
	return out, nil
}

// ownershipDiff compares two sorted, non-overlapping sets and returns the
// spans where space owned by `a` carries different data in `b`. Kept is taken
// from b (the surviving set), Lost from a (the displaced/rejected claim).
func ownershipDiff(a, b []ipRange) []Conflict {
	var out []Conflict
	j := 0
	for _, ar := range a {
		aEnc := encodeData(ar.data)
		for j < len(b) && bytes.Compare(b[j].end, ar.start) < 0 {
			j++
		}
		for k := j; k < len(b) && bytes.Compare(b[k].start, ar.end) <= 0; k++ {
			br := b[k]
			if bytes.Equal(encodeData(br.data), aEnc) {
				continue
			}
			s, e := ar.start, ar.end
			if bytes.Compare(br.start, s) > 0 {
				s = br.start
			}
			if bytes.Compare(br.end, e) < 0 {
				e = br.end
			}
			out = append(out, Conflict{
				Start: append(net.IP(nil), s...),
				End:   append(net.IP(nil), e...),
				Kept:  br.data,
				Lost:  ar.data,
			})
		}
	}
	return out
}

// Delete removes a batch of ranges by STRICT exact match: a stored range is
// removed only if both its start and end equal the ones requested. A partial or
// overlapping range is never touched — use Carve for that. Ranges that are not
// found are silently ignored. Returns how many ranges were actually removed.
//
// IMPORTANT: ranges have no stable identity in the set. Insert merges adjacent
// ranges with equal data, and merging destroys the original boundaries: after
// inserting [10-20] and [21-30] with the same data the set holds a single
// [10-30], so Delete([10-20]) matches nothing and removes nothing (it returns
// 0). Delete is only reliable for boundaries you have just observed via
// Ranges(). To remove address space regardless of how it is currently split
// into ranges, use Carve.
//
// Always pass a slice, even to delete a single range. The whole batch is
// resolved in one linear pass over the set (O(set + batch)) rather than a scan
// per delete, so deleting hundreds of thousands of ranges stays fast.
func (rs *RangeSet) Delete(ranges []Range) (int, error) {
	if len(ranges) == 0 {
		return 0, nil
	}

	// Build a multiset of the exact (start,end) keys we are asked to remove.
	type key struct{ start, end string }
	want := make(map[key]int, len(ranges))
	for _, r := range ranges {
		s, e, err := rs.normalizePair(r.Start, r.End)
		if err != nil {
			return 0, err
		}
		want[key{string(s), string(e)}]++
	}

	// Single pass: keep ranges whose key was not requested for deletion.
	removed := 0
	out := rs.ranges[:0]
	for _, ex := range rs.ranges {
		k := key{string(ex.start), string(ex.end)}
		if want[k] > 0 {
			want[k]--
			removed++
			continue
		}
		out = append(out, ex)
	}
	rs.ranges = out
	return removed, nil
}

// Carve removes a batch of spans via set-difference: any part of any stored
// range that intersects a carved span is cut out, leaving the side piece(s)
// or a hole (two ranges) as appropriate. Unlike Delete, the carved span does
// not need to match an existing range exactly.
func (rs *RangeSet) Carve(ranges []Range) error {
	for _, r := range ranges {
		s, e, err := rs.normalizePair(r.Start, r.End)
		if err != nil {
			return err
		}
		result := make([]ipRange, 0, len(rs.ranges))
		for _, ex := range rs.ranges {
			result = append(result, subtractRange(ex, s, e)...)
		}
		rs.ranges = result
	}
	return nil
}

// Subtract is a pure helper: it cuts inner out of outer and returns the
// remaining piece(s) without touching the set.
//
//	outer:  [=========================]
//	inner:        [=========]
//	result: [=====]         [=========]   (two pieces, a hole)
//
// It returns 0 pieces (inner covers outer), 1 piece (cut from a side), or
// 2 pieces (inner strictly inside outer).
func (rs *RangeSet) Subtract(outer, inner Range) ([]Range, error) {
	os, oe, err := rs.normalizePair(outer.Start, outer.End)
	if err != nil {
		return nil, err
	}
	is, ie, err := rs.normalizePair(inner.Start, inner.End)
	if err != nil {
		return nil, err
	}
	pieces := subtractRange(ipRange{start: os, end: oe, data: outer.Data}, is, ie)
	out := make([]Range, len(pieces))
	for i, p := range pieces {
		out[i] = Range{
			Start: append(net.IP(nil), p.start...),
			End:   append(net.IP(nil), p.end...),
			Data:  p.data,
		}
	}
	return out, nil
}

// Merge combines ranges that have equal data and overlap or are directly
// adjacent (touching) into single ranges. Insert already keeps the set merged,
// but Merge is useful after manual edits.
//
//	a:      [=======A=======]
//	b:              [=======A=======]                    overlaps a, same data
//	c:                               [===A===]           touches b, same data
//	d:                                        [===B===]  touches c, other data
//	result: [===============A===============][===B===]
//
// a, b and c collapse into one range — overlapping and touching are treated
// the same. d touches c but carries different data, so it stays separate.
func (rs *RangeSet) Merge() {
	rs.ranges = mergeAdjacent(rs.ranges)
}

// WriteTo serializes the set into an .mmdb file. The IP version is taken from
// the set; other options come from opts.
func (rs *RangeSet) WriteTo(out io.Writer, opts Options) (int64, error) {
	opts.IPVersion = rs.ipVer
	w := New(opts)
	for _, r := range rs.ranges {
		if err := w.AddRange(net.IP(r.start), net.IP(r.end), r.data); err != nil {
			return 0, err
		}
	}
	return w.WriteTo(out)
}

// --- internal geometry helpers ---

// subtractRange returns the parts of ex that lie outside [cs, ce].
func subtractRange(ex ipRange, cs, ce []byte) []ipRange {
	// No overlap: ex is entirely before or entirely after the cut.
	if bytes.Compare(ex.end, cs) < 0 || bytes.Compare(ex.start, ce) > 0 {
		return []ipRange{ex}
	}
	var out []ipRange
	// Left piece: ex starts before the cut.
	if bytes.Compare(ex.start, cs) < 0 {
		out = append(out, ipRange{start: ex.start, end: decBytes(cs), data: ex.data})
	}
	// Right piece: ex ends after the cut.
	if bytes.Compare(ex.end, ce) > 0 {
		out = append(out, ipRange{start: incBytes(ce), end: ex.end, data: ex.data})
	}
	return out
}

// mergeAdjacent sorts ranges and merges overlapping or directly-adjacent
// ranges that carry identical data. Data is compared by its serialized form,
// which is computed once per range (not once per comparison) so the routine
// stays linear after the initial sort.
func mergeAdjacent(ranges []ipRange) []ipRange {
	if len(ranges) <= 1 {
		return ranges
	}

	// Pair every range with its encoded data so equality is a cheap bytes.Equal.
	type encoded struct {
		r   ipRange
		enc []byte
	}
	items := make([]encoded, len(ranges))
	for i, r := range ranges {
		items[i] = encoded{r: r, enc: encodeData(r.data)}
	}
	sort.Slice(items, func(i, j int) bool {
		return bytes.Compare(items[i].r.start, items[j].r.start) < 0
	})

	out := make([]ipRange, 0, len(items))
	out = append(out, items[0].r)
	lastEnc := items[0].enc
	for _, it := range items[1:] {
		last := &out[len(out)-1]

		overlaps := bytes.Compare(it.r.start, last.end) <= 0
		nextAfterLast := incBytes(last.end)
		adjacent := nextAfterLast != nil && bytes.Equal(it.r.start, nextAfterLast)

		if (overlaps || adjacent) && bytes.Equal(lastEnc, it.enc) {
			if bytes.Compare(it.r.end, last.end) > 0 {
				last.end = it.r.end
			}
			continue
		}
		out = append(out, it.r)
		lastEnc = it.enc
	}
	return out
}

// painted is a range tagged with a priority. When ranges overlap, the one with
// the highest priority is the one that "wins" that stretch of address space.
type painted struct {
	start, end []byte
	data       DataType
	prio       int
}

// prioHeap is a max-heap of active ranges keyed by priority, used by the sweep
// line to answer "of everything covering this point, who has highest priority?"
type prioHeap []painted

func (h prioHeap) Len() int           { return len(h) }
func (h prioHeap) Less(i, j int) bool { return h[i].prio > h[j].prio }
func (h prioHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *prioHeap) Push(x any)        { *h = append(*h, x.(painted)) }
func (h *prioHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

// paintAndMerge flattens a set of prioritized, possibly-overlapping ranges into
// a sorted, non-overlapping set, then merges equal-data neighbours.
//
// It works as a classic sweep line. We cut the address space at every range
// boundary (each start, and each end+1). Between two consecutive cut points no
// range begins or ends, so a single range covers that whole slice — namely the
// active range with the highest priority. We walk the cuts left to right,
// keeping the currently-active ranges in a priority heap (adding ranges as we
// pass their start, lazily dropping them once we pass their end), and emit the
// winner for each slice. The result runs in O(n log n).
func paintAndMerge(items []painted) []ipRange {
	if len(items) == 0 {
		return nil
	}

	// Stream ranges into the sweep in start order.
	sort.Slice(items, func(i, j int) bool {
		return bytes.Compare(items[i].start, items[j].start) < 0
	})

	// Collect boundary coordinates: every start and every end+1 (skipping the
	// overflow that happens when a range ends at the maximum address).
	coords := make([][]byte, 0, len(items)*2)
	for _, it := range items {
		coords = append(coords, it.start)
		if nb := incBytes(it.end); nb != nil {
			coords = append(coords, nb)
		}
	}
	sort.Slice(coords, func(i, j int) bool { return bytes.Compare(coords[i], coords[j]) < 0 })
	// Deduplicate in place.
	w := 0
	for i := range coords {
		if i == 0 || !bytes.Equal(coords[i], coords[w-1]) {
			coords[w] = coords[i]
			w++
		}
	}
	coords = coords[:w]

	h := &prioHeap{}
	idx := 0
	out := make([]ipRange, 0, len(coords))

	for k := 0; k < len(coords); k++ {
		segStart := coords[k]

		// Activate every range that has started by this point.
		for idx < len(items) && bytes.Compare(items[idx].start, segStart) <= 0 {
			heap.Push(h, items[idx])
			idx++
		}
		// Drop ranges that have already ended before this point.
		for h.Len() > 0 && bytes.Compare((*h)[0].end, segStart) < 0 {
			heap.Pop(h)
		}
		if h.Len() == 0 {
			continue // an uncovered gap
		}

		winner := (*h)[0]
		var segEnd []byte
		if k+1 < len(coords) {
			segEnd = decBytes(coords[k+1]) // up to just before the next boundary
		} else {
			segEnd = winner.end // last slice runs to the winner's end (the max)
		}
		out = append(out, ipRange{start: segStart, end: segEnd, data: winner.data})
	}

	return mergeAdjacent(out)
}

// encodeData returns the MMDB-serialized form of a data value, used both for
// deduplication and for cheap equality checks. nil data encodes to nil.
func encodeData(d DataType) []byte {
	if d == nil {
		return nil
	}
	var b encodeBuffer
	_ = d.encode(&b)
	return b.Bytes()
}

// normalizePair normalizes start/end to the set's IP width and validates order.
func (rs *RangeSet) normalizePair(start, end net.IP) ([]byte, []byte, error) {
	s, err := normalizeIP(start, rs.ipVer)
	if err != nil {
		return nil, nil, err
	}
	e, err := normalizeIP(end, rs.ipVer)
	if err != nil {
		return nil, nil, err
	}
	if bytes.Compare(s, e) > 0 {
		return nil, nil, fmt.Errorf("range start %v is after end %v", start, end)
	}
	return s, e, nil
}

func normalizeIP(ip net.IP, ipVer int) ([]byte, error) {
	if ipVer == 4 {
		v4 := ip.To4()
		if v4 == nil {
			return nil, fmt.Errorf("%v is not an IPv4 address", ip)
		}
		return append([]byte(nil), v4...), nil
	}
	v6 := ip.To16()
	if v6 == nil {
		return nil, fmt.Errorf("%v is not an IPv6 address", ip)
	}
	return append([]byte(nil), v6...), nil
}

// incBytes returns b+1 (big-endian), or nil on overflow.
func incBytes(b []byte) []byte {
	out := append([]byte(nil), b...)
	for i := len(out) - 1; i >= 0; i-- {
		out[i]++
		if out[i] != 0 {
			return out
		}
	}
	return nil
}

// decBytes returns b-1 (big-endian), or nil on underflow.
func decBytes(b []byte) []byte {
	out := append([]byte(nil), b...)
	for i := len(out) - 1; i >= 0; i-- {
		if out[i] != 0 {
			out[i]--
			return out
		}
		out[i] = 0xff
	}
	return nil
}

// RangeFromCIDR builds a Range from a CIDR string and data.
func RangeFromCIDR(cidr string, data DataType) (Range, error) {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return Range{}, fmt.Errorf("parsing CIDR %q: %w", cidr, err)
	}
	start := ipnet.IP
	end := make(net.IP, len(start))
	for i := range start {
		end[i] = start[i] | ^ipnet.Mask[i]
	}
	return Range{Start: start, End: end, Data: data}, nil
}
