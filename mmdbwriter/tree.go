package mmdbwriter

import (
	"fmt"
	"net"
)

// node represents a single node in the MMDB binary trie.
//
// Invariant: data lives only on leaf nodes (no children). Insert maintains
// this by pushing data down when descending through a data-bearing node and
// by pruning the subtree when claiming a node. The serializer relies on it:
// it reads data exclusively from leaves.
type node struct {
	left  *node
	right *node
	data  DataType
}

// Tree is the binary trie that holds IP network to data mappings.
type Tree struct {
	root     *node
	ipVer    int // 4 or 6
	numNodes int
}

// NewTree creates a new tree for the given IP version (4 or 6).
func NewTree(ipVersion int) *Tree {
	if ipVersion != 4 && ipVersion != 6 {
		panic("ipVersion must be 4 or 6")
	}
	return &Tree{
		root:  &node{},
		ipVer: ipVersion,
	}
}

// Insert adds a network (CIDR) to the tree with associated data, with
// last-insert-wins semantics that are correct for nested networks too:
//
//   - inserting a network erases everything previously stored inside it
//     (the whole subtree is replaced by the new data);
//   - inserting a network inside a larger one that already has data splits
//     the larger network: the new data owns the inserted subnet, while the
//     rest of the original network keeps its old data (push-down).
func (t *Tree) Insert(network *net.IPNet, data DataType) error {
	ip := network.IP
	ones, bits := network.Mask.Size()

	if t.ipVer == 4 {
		if bits != 32 {
			return fmt.Errorf("expected IPv4 network, got /%d bits", bits)
		}
		ip = ip.To4()
		if ip == nil {
			return fmt.Errorf("invalid IPv4 address")
		}
	} else {
		if bits != 128 {
			return fmt.Errorf("expected IPv6 network, got /%d bits", bits)
		}
		ip = ip.To16()
		if ip == nil {
			return fmt.Errorf("invalid IPv6 address")
		}
	}

	current := t.root
	for i := 0; i < ones; i++ {
		// Descending through a node that already holds data: push the data
		// down to both children so the half we are not entering keeps it.
		if current.data != nil {
			current.left = &node{data: current.data}
			current.right = &node{data: current.data}
			current.data = nil
			t.numNodes += 2
		}

		byteIdx := i / 8
		bitIdx := 7 - (i % 8)
		bit := (ip[byteIdx] >> bitIdx) & 1

		if bit == 0 {
			if current.left == nil {
				current.left = &node{}
				t.numNodes++
			}
			current = current.left
		} else {
			if current.right == nil {
				current.right = &node{}
				t.numNodes++
			}
			current = current.right
		}
	}

	// Claim the whole network: drop any more-specific entries beneath it so
	// the new data owns the entire subtree (last insert wins).
	current.left = nil
	current.right = nil
	current.data = data
	return nil
}

// InsertCIDR is a convenience wrapper that parses a CIDR string.
func (t *Tree) InsertCIDR(cidr string, data DataType) error {
	_, network, err := net.ParseCIDR(cidr)
	if err != nil {
		return fmt.Errorf("parsing CIDR %q: %w", cidr, err)
	}
	return t.Insert(network, data)
}

// InsertRange inserts data for a range of IPs (from start to end, inclusive).
// It decomposes the range into minimal CIDR blocks.
func (t *Tree) InsertRange(start, end net.IP, data DataType) error {
	networks := rangeToNetworks(start, end, t.ipVer)
	for _, n := range networks {
		if err := t.Insert(n, data); err != nil {
			return err
		}
	}
	return nil
}

// countNodes counts total nodes (for serialization).
func (t *Tree) countNodes() int {
	count := 0
	var walk func(n *node)
	walk = func(n *node) {
		if n == nil {
			return
		}
		count++
		walk(n.left)
		walk(n.right)
	}
	walk(t.root)
	return count
}

// rangeToNetworks converts an IP range to a list of CIDR networks.
func rangeToNetworks(start, end net.IP, ipVer int) []*net.IPNet {
	var results []*net.IPNet
	bitLen := 32
	if ipVer == 6 {
		bitLen = 128
		start = start.To16()
		end = end.To16()
	} else {
		start = start.To4()
		end = end.To4()
	}

	for compareIPs(start, end) <= 0 {
		maxBits := bitLen
		for maxBits > 0 {
			mask := net.CIDRMask(maxBits-1, bitLen)
			network := start.Mask(mask)
			if !network.Equal(start) {
				break
			}
			lastIP := lastAddr(start, maxBits-1, bitLen)
			if compareIPs(lastIP, end) > 0 {
				break
			}
			maxBits--
		}

		mask := net.CIDRMask(maxBits, bitLen)
		results = append(results, &net.IPNet{IP: start, Mask: mask})

		last := lastAddr(start, maxBits, bitLen)
		start = nextIP(last, bitLen)
		if start == nil {
			break
		}
	}
	return results
}

// compareIPs compares two equal-length IPs byte by byte, returning -1, 0 or 1.
func compareIPs(a, b net.IP) int {
	for i := range a {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	return 0
}

// lastAddr returns the highest address in the network defined by ip/prefixLen,
// i.e. the broadcast-style address with all host bits set to 1.
func lastAddr(ip net.IP, prefixLen, bitLen int) net.IP {
	result := make(net.IP, len(ip))
	copy(result, ip)
	mask := net.CIDRMask(prefixLen, bitLen)
	for i := range result {
		result[i] |= ^mask[i]
	}
	return result
}

// nextIP returns ip+1, or nil if ip is the maximum address (overflow), which
// is how rangeToNetworks knows it has reached the end of the address space.
func nextIP(ip net.IP, bitLen int) net.IP {
	result := make(net.IP, len(ip))
	copy(result, ip)
	for i := len(result) - 1; i >= 0; i-- {
		result[i]++
		if result[i] != 0 {
			return result
		}
	}
	return nil // overflow
}
