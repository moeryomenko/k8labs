package snapshot

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"unicode/utf8"
)

// ReadBacking reads only the qcow2 header and backing filename. A non-qcow
// file returns an empty string. Malformed or unknown qcow versions are errors.
func ReadBacking(path string) (name string, result error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer func() { result = errors.Join(result, f.Close()) }()

	info, err := f.Stat()
	if err != nil {
		return "", err
	}

	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular qcow2 file")
	}

	var head [104]byte

	n, err := io.ReadFull(f, head[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}

	if n < 4 || string(head[:4]) != "QFI\xfb" {
		return "", nil
	}

	if n < 72 {
		return "", fmt.Errorf("truncated qcow2 header")
	}

	return readBackingName(f, info, head)
}

func readBackingName(f *os.File, info os.FileInfo, head [104]byte) (string, error) {
	version := binary.BigEndian.Uint32(head[4:8])
	if version != 2 && version != 3 {
		return "", fmt.Errorf("unsupported qcow2 version %d", version)
	}

	offset := binary.BigEndian.Uint64(head[8:16])

	size := binary.BigEndian.Uint32(head[16:20])
	if offset == 0 && size == 0 {
		return "", nil
	}

	fileOffset, err := validateBackingExtent(info, offset, size)
	if err != nil {
		return "", err
	}

	b := make([]byte, size)
	if _, err = f.ReadAt(b, fileOffset); err != nil {
		return "", err
	}

	if !utf8.Valid(b) {
		return "", fmt.Errorf("invalid qcow2 backing filename")
	}

	name := strings.TrimRight(string(b), "\x00")
	if strings.ContainsRune(name, 0) {
		return "", fmt.Errorf("invalid qcow2 backing filename")
	}

	return name, nil
}

func validateBackingExtent(info os.FileInfo, offset uint64, size uint32) (int64, error) {
	if offset == 0 || size == 0 || size > 1<<20 || offset > 1<<63-1 || offset+uint64(size) < offset {
		return 0, fmt.Errorf("invalid qcow2 backing offset or size")
	}

	fileSize := info.Size()
	if fileSize < 0 {
		return 0, fmt.Errorf("invalid qcow2 file size")
	}

	if offset+uint64(size) > uint64(fileSize) {
		return 0, fmt.Errorf("qcow2 backing path outside file")
	}

	return int64(offset), nil
}
