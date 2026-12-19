package snapshot

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"syscall"
)

const (
	qcow2Magic          = "QFI\xfb"
	qcow2HeaderBytes    = 128
	qcow2V3HeaderBytes  = 104
	qcow2MaxBackingSize = 1 << 20
)

type qcow2Header struct {
	version       uint32
	backingFile   *string
	backingFormat *string
}

type qcow2HeaderError struct {
	detail string
}

func (e *qcow2HeaderError) Error() string { return e.detail }

// ReadBacking reads only the qcow2 header and backing filename. A non-qcow
// file returns an empty string. Malformed or unknown qcow versions are errors.
func ReadBacking(path string) (name string, result error) {
	header, found, err := readQcow2Header(path)
	if err != nil || !found || header.backingFile == nil {
		return "", err
	}

	return *header.backingFile, nil
}

func readQcow2Header(path string) (header qcow2Header, found bool, result error) {
	info, err := os.Lstat(path)
	if err != nil {
		return header, false, readFailure(path, err)
	}

	if !info.Mode().IsRegular() {
		return header, false, fmt.Errorf("not a regular qcow2 file")
	}

	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return header, false, readFailure(path, err)
	}

	defer func() { result = errors.Join(result, f.Close()) }()

	return readQcow2HeaderFrom(f, path, info.Size())
}

func readFailure(path string, err error) error {
	detail := err.Error()
	switch {
	case errors.Is(err, os.ErrNotExist):
		detail = "No such file or directory (os error 2)"
	case errors.Is(err, os.ErrPermission):
		detail = "Permission denied (os error 13)"
	}

	return fmt.Errorf("failed to read %s\n  caused by: %s", path, detail)
}

func readQcow2HeaderFrom(f *os.File, path string, size int64) (header qcow2Header, found bool, result error) {
	if size < 4 {
		return header, false, nil
	}

	var magic [4]byte
	if _, err := f.ReadAt(magic[:], 0); err != nil {
		return header, false, err
	}

	if string(magic[:]) != qcow2Magic {
		return header, false, nil
	}

	if size < qcow2HeaderBytes {
		return header, false, &qcow2HeaderError{fmt.Sprintf(
			"%s is shorter than a qcow2 header (%d bytes read)",
			path,
			size,
		)}
	}

	data := make([]byte, qcow2HeaderBytes)
	if _, err := f.ReadAt(data, 0); err != nil {
		return header, false, err
	}

	version := binary.BigEndian.Uint32(data[4:8])
	switch version {
	case 2:
		header.version = version

		backing, err := readV2Backing(f, size)
		if err != nil {
			return header, true, err
		}

		header.backingFile = backing

		return header, true, nil
	case 3:
		header.version = version
		return readV3Header(f, path, size, data)
	default:
		return header, true, &qcow2HeaderError{fmt.Sprintf(
			"%s: qcow2 format version %d is not supported",
			path,
			version,
		)}
	}
}

func readV2Backing(f *os.File, size int64) (name *string, result error) {
	length := size - 8
	if length > qcow2MaxBackingSize {
		length = qcow2MaxBackingSize
	}

	buffer := make([]byte, length)
	if _, err := f.ReadAt(buffer, 8); err != nil {
		return nil, err
	}

	end := bytes.IndexByte(buffer, 0)
	if end < 0 {
		return nil, nil
	}

	return lossyName(buffer[:end]), nil
}

func readV3Header(
	f *os.File,
	path string,
	size int64,
	header []byte,
) (qcow2Header, bool, error) {
	backing, err := readV3Backing(f, path, size, header)
	if err != nil {
		return qcow2Header{}, true, err
	}

	format, err := readV3BackingFormat(f, path, size, header)
	if err != nil {
		return qcow2Header{}, true, err
	}

	return qcow2Header{
		version:       3,
		backingFile:   backing,
		backingFormat: format,
	}, true, nil
}

func readV3Backing(f *os.File, path string, size int64, header []byte) (*string, error) {
	offset := binary.BigEndian.Uint64(header[8:16])

	length := binary.BigEndian.Uint32(header[16:20])
	if offset == 0 || length == 0 {
		return nil, nil
	}

	end := offset + uint64(length)
	if end < offset {
		return nil, malformedHeader(path, "backing_file_size")
	}

	if offset < qcow2V3HeaderBytes || offset > math.MaxInt64 ||
		end > uint64(size) { // #nosec G115 -- size is a nonnegative stat length.
		return nil, malformedHeader(path, "backing_file_offset")
	}

	if uint64(length) > qcow2MaxBackingSize {
		return nil, malformedHeader(path, "backing_file_size")
	}

	buffer := make([]byte, length)
	if _, err := f.ReadAt(buffer, int64(offset)); err != nil {
		return nil, err
	}

	return lossyName(bytes.TrimRight(buffer, "\x00")), nil
}

func readV3BackingFormat(f *os.File, path string, size int64, header []byte) (*string, error) {
	offset := binary.BigEndian.Uint64(header[88:96])
	if offset == 0 {
		return nil, nil
	}

	prefix, err := readExtendedPrefix(f, path, size, offset)
	if err != nil {
		return nil, err
	}

	length := uint64(binary.BigEndian.Uint32(prefix[4:8]))

	return readExtendedFormat(f, path, size, offset, length)
}

func readExtendedPrefix(f *os.File, path string, size int64, offset uint64) ([]byte, error) {
	if offset > math.MaxInt64 || offset+8 < offset ||
		offset+8 > uint64(size) { // #nosec G115 -- size is a nonnegative stat length.
		return nil, malformedHeader(path, "extended_header")
	}

	prefix := make([]byte, 8)
	if _, err := f.ReadAt(prefix, int64(offset)); err != nil {
		return nil, err
	}

	return prefix, nil
}

func readExtendedFormat(f *os.File, path string, size int64, offset, length uint64) (*string, error) {
	if length == 0 {
		return nil, nil
	}

	if length > qcow2MaxBackingSize || offset+8+length < offset+8 ||
		offset+8+length > uint64(size) { // #nosec G115 -- size is a nonnegative stat length.
		return nil, malformedHeader(path, "backing_file_format")
	}

	buffer := make([]byte, length)
	if _, err := f.ReadAt(buffer, int64(offset+8)); err != nil { // #nosec G115 -- bounds checked against nonnegative file size.
		return nil, err
	}

	return lossyName(buffer), nil
}

func malformedHeader(path, field string) error {
	return &qcow2HeaderError{fmt.Sprintf(
		"%s: qcow2 header has a malformed %s field",
		path,
		field,
	)}
}

func lossyName(raw []byte) *string {
	name := strings.ToValidUTF8(string(raw), "\uFFFD")
	if name == "" {
		return nil
	}

	return &name
}
