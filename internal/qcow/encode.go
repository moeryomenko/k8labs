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
	g, err := validateEncodeArguments(ctx, raw, rawSize, dst)
	if err != nil {
		return err
	}

	offsets := calculateOffsets(g)

	block := make([]byte, clusterSize)
	if err := writeHeaderCluster(ctx, dst, block, rawSize, g, offsets); err != nil {
		return err
	}

	if err := writeRefTable(ctx, dst, block, g, offsets); err != nil {
		return err
	}

	if err := writeRefBlocks(ctx, dst, block, g); err != nil {
		return err
	}

	if err := writeL1Tables(ctx, dst, block, g, offsets); err != nil {
		return err
	}

	if err := writeL2Tables(ctx, dst, block, g, offsets); err != nil {
		return err
	}

	if err := writeDataClusters(ctx, raw, dst, block, rawSize, g); err != nil {
		return err
	}

	return checkTrailingInput(ctx, raw)
}

type layoutOffsets struct {
	refTable, refStart, l1Start, l2Start, dataStart uint64
}

func calculateOffsets(g geometry) layoutOffsets {
	refTable := uint64(1)
	refStart := refTable + g.refTableClusters
	l1Start := refStart + g.refblocks
	l2Start := l1Start + g.l1Clusters
	dataStart := l2Start + g.l1

	return layoutOffsets{
		refTable:  refTable,
		refStart:  refStart,
		l1Start:   l1Start,
		l2Start:   l2Start,
		dataStart: dataStart,
	}
}

func validateEncodeArguments(ctx context.Context, raw io.Reader, rawSize int64, dst io.Writer) (geometry, error) {
	if ctx == nil || raw == nil || dst == nil {
		return geometry{}, errors.New("context, reader and writer are required")
	}

	if rawSize <= 0 {
		return geometry{}, errors.New("raw size must be positive, sector-aligned and at most 64 GiB")
	}

	g, err := layout(rawSize)
	if err != nil {
		return geometry{}, err
	}

	if g.l1 > math.MaxUint32 || g.refTableClusters > math.MaxUint32 {
		return geometry{}, errors.New("qcow2 metadata exceeds header limits")
	}

	if err := ctx.Err(); err != nil {
		return geometry{}, err
	}

	return g, nil
}

func writeHeaderCluster(
	ctx context.Context,
	dst io.Writer,
	block []byte,
	rawSize int64,
	g geometry,
	offsets layoutOffsets,
) error {
	if rawSize <= 0 {
		return errors.New("raw size must be positive, sector-aligned and at most 64 GiB")
	}

	if g.l1 > math.MaxUint32 {
		return errors.New("qcow2 metadata exceeds header limits")
	}

	if g.refTableClusters > math.MaxUint32 {
		return errors.New("qcow2 metadata exceeds header limits")
	}

	binary.BigEndian.PutUint32(block[0:4], 0x514649fb)
	binary.BigEndian.PutUint32(block[4:8], 3)
	binary.BigEndian.PutUint32(block[20:24], 16)
	binary.BigEndian.PutUint64(block[24:32], uint64(rawSize))
	binary.BigEndian.PutUint32(block[36:40], uint32(g.l1))
	binary.BigEndian.PutUint64(block[40:48], offsets.l1Start*clusterSize)
	binary.BigEndian.PutUint64(block[48:56], offsets.refTable*clusterSize)
	binary.BigEndian.PutUint32(block[56:60], uint32(g.refTableClusters))
	binary.BigEndian.PutUint32(block[96:100], 4)
	binary.BigEndian.PutUint32(block[100:104], 104)

	return writeQCOWCluster(ctx, dst, block)
}

func writeRefTable(ctx context.Context, dst io.Writer, block []byte, g geometry, offsets layoutOffsets) error {
	for c := uint64(0); c < g.refTableClusters; c++ {
		clear(block)

		for j := uint64(0); j < entriesPerCluster; j++ {
			index := c*entriesPerCluster + j
			if index >= g.refblocks {
				break
			}

			binary.BigEndian.PutUint64(block[j*8:], (offsets.refStart+index)*clusterSize)
		}

		if err := writeQCOWCluster(ctx, dst, block); err != nil {
			return err
		}
	}

	return nil
}

func writeRefBlocks(ctx context.Context, dst io.Writer, block []byte, g geometry) error {
	for c := uint64(0); c < g.refblocks; c++ {
		clear(block)

		for j := uint64(0); j < refsPerCluster; j++ {
			if c*refsPerCluster+j >= g.total {
				break
			}

			binary.BigEndian.PutUint16(block[j*2:], 1)
		}

		if err := writeQCOWCluster(ctx, dst, block); err != nil {
			return err
		}
	}

	return nil
}

func writeL1Tables(ctx context.Context, dst io.Writer, block []byte, g geometry, offsets layoutOffsets) error {
	for c := uint64(0); c < g.l1Clusters; c++ {
		clear(block)

		for j := uint64(0); j < entriesPerCluster; j++ {
			index := c*entriesPerCluster + j
			if index >= g.l1 {
				break
			}

			binary.BigEndian.PutUint64(block[j*8:], (offsets.l2Start+index)*clusterSize|copied)
		}

		if err := writeQCOWCluster(ctx, dst, block); err != nil {
			return err
		}
	}

	return nil
}

func writeL2Tables(ctx context.Context, dst io.Writer, block []byte, g geometry, offsets layoutOffsets) error {
	for c := uint64(0); c < g.l1; c++ {
		clear(block)

		for j := uint64(0); j < entriesPerCluster; j++ {
			index := c*entriesPerCluster + j
			if index >= g.data {
				break
			}

			binary.BigEndian.PutUint64(block[j*8:], (offsets.dataStart+index)*clusterSize|copied)
		}

		if err := writeQCOWCluster(ctx, dst, block); err != nil {
			return err
		}
	}

	return nil
}

func writeDataClusters(
	ctx context.Context,
	raw io.Reader,
	dst io.Writer,
	block []byte,
	rawSize int64,
	g geometry,
) error {
	remaining := rawSize

	for c := uint64(0); c < g.data; c++ {
		clear(block)

		n := int64(clusterSize)
		if remaining < n {
			n = remaining
		}

		if err := readExactly(ctx, raw, block[:int(n)]); err != nil {
			return fmt.Errorf("raw input: %w", err)
		}

		if err := writeQCOWCluster(ctx, dst, block); err != nil {
			return err
		}

		remaining -= n
	}

	return nil
}

func checkTrailingInput(ctx context.Context, raw io.Reader) error {
	var extra [1]byte

	n, err := readOnce(ctx, raw, extra[:])
	if n > 0 {
		return errors.New("raw input has trailing data")
	}

	if !errors.Is(err, io.EOF) {
		if err == nil {
			return io.ErrNoProgress
		}

		return err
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
