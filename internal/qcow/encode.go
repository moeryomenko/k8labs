// Package qcow encodes bounded, standalone qcow2 images for isolated artifacts.
package qcow

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

const (
	clusterSize       uint64 = 65536
	entriesPerCluster        = clusterSize / 8
	refsPerCluster           = clusterSize / 2
	maxRawSize        int64  = 64 << 30
	copied            uint64 = 1 << 63
)

type geometry struct{ data, l1, refblocks, refTableClusters, l1Clusters, total uint64 }

func ceilDiv(n, d uint64) uint64 { return (n + d - 1) / d }
func layout(size int64) (geometry, error) {
	if size <= 0 || size > maxRawSize || size%512 != 0 {
		return geometry{}, errors.New("raw size must be positive, sector-aligned and at most 64 GiB")
	}
	g := geometry{}
	g.data = ceilDiv(uint64(size), clusterSize)
	g.l1 = ceilDiv(g.data, entriesPerCluster)
	g.l1Clusters = ceilDiv(g.l1, entriesPerCluster)
	// The refcount blocks themselves need refcounts, so iterate to a fixed point.
	for {
		g.refTableClusters = ceilDiv(g.refblocks*8, clusterSize)
		if g.refTableClusters == 0 {
			g.refTableClusters = 1
		}
		g.total = 1 + g.refTableClusters + g.refblocks + g.l1Clusters + g.l1 + g.data
		next := ceilDiv(g.total, refsPerCluster)
		if next == g.refblocks {
			break
		}
		g.refblocks = next
	}
	return g, nil
}

// Encode streams a dense, uncompressed qcow2 v3 image. rawSize must be a
// positive multiple of 512 bytes, at most 64 GiB. It rejects short or trailing
// input. It uses bounded memory and writes each allocated cluster exactly once.
// On any error the caller must discard dst; already written bytes are not
// rolled back. Cancellation is checked between I/O calls; a blocked reader or
// writer must itself be interruptible by its owner.
func Encode(ctx context.Context, raw io.Reader, rawSize int64, dst io.Writer) error {
	if ctx == nil || raw == nil || dst == nil {
		return errors.New("context, reader and writer are required")
	}
	if rawSize <= 0 {
		return errors.New("raw size must be positive, sector-aligned and at most 64 GiB")
	}
	g, err := layout(rawSize)
	if err != nil {
		return err
	}
	if g.l1 > math.MaxUint32 || g.refTableClusters > math.MaxUint32 {
		return errors.New("qcow2 metadata exceeds header limits")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	refTable := uint64(1)
	refStart := refTable + g.refTableClusters
	l1Start := refStart + g.refblocks
	l2Start := l1Start + g.l1Clusters
	dataStart := l2Start + g.l1
	block := make([]byte, clusterSize)
	put32 := func(off int, v uint32) { binary.BigEndian.PutUint32(block[off:off+4], v) }
	put64 := func(off int, v uint64) { binary.BigEndian.PutUint64(block[off:off+8], v) }
	put32(0, 0x514649fb)
	put32(4, 3)
	put32(20, 16)
	put64(24, uint64(rawSize))
	put32(36, uint32(g.l1))
	put64(40, l1Start*clusterSize)
	put64(48, refTable*clusterSize)
	put32(56, uint32(g.refTableClusters))
	put32(96, 4)
	put32(100, 104)
	write := func() error { return writeQCOWCluster(ctx, dst, block) }
	if err := write(); err != nil {
		return err
	}
	for c := uint64(0); c < g.refTableClusters; c++ {
		clear(block)
		for j := uint64(0); j < entriesPerCluster; j++ {
			index := c*entriesPerCluster + j
			if index >= g.refblocks {
				break
			}
			binary.BigEndian.PutUint64(block[j*8:], (refStart+index)*clusterSize)
		}
		if err := write(); err != nil {
			return err
		}
	}
	for c := uint64(0); c < g.refblocks; c++ {
		clear(block)
		for j := uint64(0); j < refsPerCluster; j++ {
			if c*refsPerCluster+j >= g.total {
				break
			}
			binary.BigEndian.PutUint16(block[j*2:], 1)
		}
		if err := write(); err != nil {
			return err
		}
	}
	for c := uint64(0); c < g.l1Clusters; c++ {
		clear(block)
		for j := uint64(0); j < entriesPerCluster; j++ {
			index := c*entriesPerCluster + j
			if index >= g.l1 {
				break
			}
			binary.BigEndian.PutUint64(block[j*8:], (l2Start+index)*clusterSize|copied)
		}
		if err := write(); err != nil {
			return err
		}
	}
	for c := uint64(0); c < g.l1; c++ {
		clear(block)
		for j := uint64(0); j < entriesPerCluster; j++ {
			index := c*entriesPerCluster + j
			if index >= g.data {
				break
			}
			binary.BigEndian.PutUint64(block[j*8:], (dataStart+index)*clusterSize|copied)
		}
		if err := write(); err != nil {
			return err
		}
	}
	remaining := rawSize
	for c := uint64(0); c < g.data; c++ {
		clear(block)
		n := int64(clusterSize)
		if remaining < n {
			n = remaining
		}
		if err = readExactly(ctx, raw, block[:int(n)]); err != nil {
			return fmt.Errorf("raw input: %w", err)
		}
		if err := write(); err != nil {
			return err
		}
		remaining -= n
	}
	var extra [1]byte
	n, e := readOnce(ctx, raw, extra[:])
	if n > 0 {
		return errors.New("raw input has trailing data")
	}
	if !errors.Is(e, io.EOF) {
		if e == nil {
			return io.ErrNoProgress
		}
		return e
	}
	return nil
}

func writeQCOWCluster(ctx context.Context, dst io.Writer, block []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	n, e := dst.Write(block)
	if n < 0 || n > len(block) {
		return errors.New("invalid writer count")
	}
	if e != nil {
		return e
	}
	if n != len(block) {
		return io.ErrShortWrite
	}
	return nil
}

func readOnce(ctx context.Context, r io.Reader, b []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.Read(b)
	if n < 0 || n > len(b) {
		return 0, errors.New("invalid reader count")
	}
	return n, err
}

func readExactly(ctx context.Context, r io.Reader, b []byte) error {
	for len(b) > 0 {
		n, err := readOnce(ctx, r, b)
		b = b[n:]
		if err != nil {
			if errors.Is(err, io.EOF) && len(b) > 0 {
				return io.ErrUnexpectedEOF
			}
			if len(b) == 0 && errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if n == 0 {
			return io.ErrNoProgress
		}
	}
	return nil
}
