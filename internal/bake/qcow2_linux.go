//go:build linux

package bake

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
)

// qcowHeader checks basic standalone QCOW2 geometry. This is not a full
// allocation table, filesystem, bootability, or provenance verification.
func qcowHeader(f *os.File, size int64) error {
	if size < 0 {
		return errors.New("invalid qcow2 size")
	}
	h := make([]byte, 104)
	if _, err := io.ReadFull(f, h); err != nil {
		return errors.New("truncated qcow2 header")
	}
	if string(h[:4]) != "QFI\xfb" {
		return errors.New("invalid qcow2 magic")
	}
	u32 := func(n int) uint32 { return binary.BigEndian.Uint32(h[n : n+4]) }
	u64 := func(n int) uint64 { return binary.BigEndian.Uint64(h[n : n+8]) }
	version, bits := u32(4), u32(20)
	if (version != 2 && version != 3) || bits < 9 || bits > 21 || u64(8) != 0 || u32(16) != 0 || u64(24) == 0 ||
		u32(32) != 0 ||
		u32(60) != 0 ||
		u64(64) != 0 {
		return errors.New("unsupported qcow2 geometry or backing file")
	}
	cluster := uint64(1) << bits
	l1n, l1 := uint64(u32(36)), u64(40)
	ref, refn := u64(48), uint64(u32(56))
	limit := uint64(size)
	if l1n == 0 || refn == 0 || l1%cluster != 0 || ref%cluster != 0 || l1 < cluster || ref < cluster || l1 > limit ||
		ref > limit ||
		l1n > (limit-l1)/8 ||
		refn > (limit-ref)/cluster {
		return errors.New("invalid qcow2 metadata extent")
	}
	l1end := l1 + l1n*8
	refend := ref + refn*cluster
	if l1 < refend && ref < l1end {
		return errors.New("overlapping qcow2 metadata")
	}
	// The first refcount table entry must identify a real, separate refcount
	// block that accounts for the header cluster. Empty/truncated tables are
	// not accepted as a standalone image.
	var entry [8]byte
	if ref > math.MaxInt64 {
		return errors.New("invalid refcount table offset")
	}
	if _, err := f.ReadAt(entry[:], int64(ref)); err != nil {
		return errors.New("unreadable refcount table")
	}
	refblock := binary.BigEndian.Uint64(entry[:])
	if refblock < cluster || refblock%cluster != 0 || refblock > limit || cluster > limit-refblock ||
		refblock < l1end && l1 < refblock+cluster ||
		refblock < refend && ref < refblock+cluster {
		return errors.New("invalid refcount block")
	}
	return validateRefcountAndFeatures(f, u32, u64, version, cluster, refblock)
}

func validateRefcountAndFeatures(
	f *os.File,
	u32 func(n int) uint32,
	u64 func(n int) uint64,
	version uint32,
	cluster, refblock uint64,
) error {
	var first [2]byte
	if refblock > math.MaxInt64 {
		return errors.New("invalid refcount block offset")
	}
	if _, err := f.ReadAt(first[:], int64(refblock)); err != nil || binary.BigEndian.Uint16(first[:]) == 0 {
		return errors.New("missing header refcount")
	}
	if version == 3 && (u64(72) != 0 || u32(96) != 4 || u32(100) < 104 || uint64(u32(100)) > cluster) {
		return errors.New("unsupported qcow2 v3 features")
	}
	_, err := f.Seek(0, io.SeekStart)
	return err
}
