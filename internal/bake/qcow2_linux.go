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

	limit := uint64(size)

	h := make([]byte, 104)
	if _, err := io.ReadFull(f, h); err != nil {
		return errors.New("truncated qcow2 header")
	}

	if string(h[:4]) != "QFI\xfb" {
		return errors.New("invalid qcow2 magic")
	}

	u32 := func(n int) uint32 { return binary.BigEndian.Uint32(h[n : n+4]) }
	u64 := func(n int) uint64 { return binary.BigEndian.Uint64(h[n : n+8]) }

	return validateQCOWHeader(f, h, limit, u32, u64)
}

func validateQCOWHeader(
	f *os.File,
	h []byte,
	limit uint64,
	u32 func(n int) uint32,
	u64 func(n int) uint64,
) error {
	version, bits := u32(4), u32(20)
	if invalidQCOWVersion(version, bits) || invalidQCOWReservedFields(h) {
		return errors.New("unsupported qcow2 geometry or backing file")
	}

	cluster := uint64(1) << bits
	l1n, l1 := uint64(u32(36)), u64(40)

	ref, refn := u64(48), uint64(u32(56))
	if invalidQCOWExtentBounds(l1n, l1, refn, ref, cluster, limit) ||
		invalidQCOWTableSizes(l1n, l1, refn, ref, limit, cluster) {
		return errors.New("invalid qcow2 metadata extent")
	}

	l1end := l1 + l1n*8

	refend := ref + refn*cluster
	if l1 < refend && ref < l1end {
		return errors.New("overlapping qcow2 metadata")
	}

	refblock, err := readQCOWRefcountBlock(f, ref, cluster, limit, l1, l1end, refend)
	if err != nil {
		return err
	}

	return validateRefcountAndFeatures(f, u32, u64, version, cluster, refblock)
}

func invalidQCOWVersion(version, bits uint32) bool {
	return (version != 2 && version != 3) || bits < 9 || bits > 21
}

func invalidQCOWReservedFields(h []byte) bool {
	return binary.BigEndian.Uint64(h[8:16]) != 0 ||
		binary.BigEndian.Uint32(h[16:20]) != 0 ||
		binary.BigEndian.Uint64(h[24:32]) == 0 ||
		binary.BigEndian.Uint32(h[32:36]) != 0 ||
		binary.BigEndian.Uint32(h[60:64]) != 0 ||
		binary.BigEndian.Uint64(h[64:72]) != 0
}

func invalidQCOWExtentBounds(l1n, l1, refn, ref, cluster, limit uint64) bool {
	return l1n == 0 || refn == 0 || l1%cluster != 0 || ref%cluster != 0 ||
		l1 < cluster || ref < cluster || l1 > limit || ref > limit
}

func invalidQCOWTableSizes(l1n, l1, refn, ref, limit, cluster uint64) bool {
	return l1n > (limit-l1)/8 || refn > (limit-ref)/cluster
}

// The first refcount table entry must identify a real, separate refcount
// block that accounts for the header cluster. Empty/truncated tables are
// not accepted as a standalone image.
func readQCOWRefcountBlock(
	f *os.File,
	ref, cluster, limit, l1, l1end, refend uint64,
) (uint64, error) {
	if ref > math.MaxInt64 {
		return 0, errors.New("invalid refcount table offset")
	}

	var entry [8]byte
	if _, err := f.ReadAt(entry[:], int64(ref)); err != nil {
		return 0, errors.New("unreadable refcount table")
	}

	refblock := binary.BigEndian.Uint64(entry[:])
	if invalidRefcountBlock(refblock, cluster, limit, l1, l1end, ref, refend) {
		return 0, errors.New("invalid refcount block")
	}

	return refblock, nil
}

func invalidRefcountBlock(refblock, cluster, limit, l1, l1end, ref, refend uint64) bool {
	return refblock < cluster || refblock%cluster != 0 || refblock > limit ||
		cluster > limit-refblock ||
		refblock < l1end && l1 < refblock+cluster ||
		refblock < refend && ref < refblock+cluster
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
