package qcow

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"testing"
)

// inspectImage is an independent reader for the emitted header, tables and
// refcounts; it does not use layout or encoder offsets.
func inspectImage(data, expected []byte) error {
	fail := errors.New("invalid image")
	if len(data) < 65536 || string(data[:4]) != "QFI\xfb" {
		return fail
	}

	u32 := func(n int) uint32 { return binary.BigEndian.Uint32(data[n : n+4]) }

	u64 := func(n int) uint64 { return binary.BigEndian.Uint64(data[n : n+8]) }
	if u32(4) != 3 || u32(20) != 16 || u64(24) != uint64(len(expected)) || u32(32) != 0 || u32(60) != 0 || u64(8) != 0 ||
		u32(96) != 4 ||
		u32(100) != 104 ||
		u64(72) != 0 ||
		u64(80) != 0 ||
		u64(88) != 0 ||
		len(data)%65536 != 0 {
		return fail
	}

	l1 := u64(40)
	reftable := u64(48)

	count := uint64(len(data) / 65536)
	if l1 >= uint64(len(data)) || reftable >= uint64(len(data)) {
		return fail
	}

	for host := uint64(0); host < count; host++ {
		tableIndex := host / 32768

		pos := reftable + tableIndex*8
		if pos+8 > uint64(len(data)) {
			return fail
		}

		ref := binary.BigEndian.Uint64(data[pos:])

		idx := ref + (host%32768)*2
		if idx+2 > uint64(len(data)) || binary.BigEndian.Uint16(data[idx:]) != 1 {
			return fail
		}
	}

	got := make([]byte, 0, len(expected))

	clusters := (len(expected) + 65535) / 65536
	for i := 0; i < clusters; i++ {
		p := l1 + uint64(i/8192)*8
		if p+8 > uint64(len(data)) {
			return fail
		}

		l2 := binary.BigEndian.Uint64(data[p:]) &^ uint64(1<<63)

		p = l2 + uint64(i%8192)*8
		if p+8 > uint64(len(data)) {
			return fail
		}

		disk := binary.BigEndian.Uint64(data[p:])
		if disk>>63 != 1 {
			return fail
		}

		disk &^= 1 << 63
		if disk%65536 != 0 || disk+65536 > uint64(len(data)) {
			return fail
		}

		take := len(expected) - len(got)
		if take > 65536 {
			take = 65536
		}

		got = append(got, data[disk:disk+uint64(take)]...)
		for _, v := range data[disk+uint64(take) : disk+65536] {
			if v != 0 {
				return fail
			}
		}
	}

	if !bytes.Equal(got, expected) {
		return fail
	}

	return nil
}

func TestEncodeIndependentMetadataAndPayload(t *testing.T) {
	for _, size := range []int{512, 65536, 65536 + 512, 3 * 65536} {
		t.Run(fmtSize(size), func(t *testing.T) {
			raw := make([]byte, size)

			n, err := rand.New(rand.NewSource(int64(size))).Read(raw)
			if err != nil || n != len(raw) {
				t.Fatalf("random input: read=%d error=%v", n, err)
			}

			var out bytes.Buffer
			if err := Encode(context.Background(), bytes.NewReader(raw), int64(size), &out); err != nil {
				t.Fatal(err)
			}

			if err := inspectImage(out.Bytes(), raw); err != nil {
				t.Fatal(err)
			}

			again := new(bytes.Buffer)
			if err := Encode(context.Background(), bytes.NewReader(raw), int64(size), again); err != nil ||
				!bytes.Equal(out.Bytes(), again.Bytes()) {
				t.Fatal("encoding not deterministic", err)
			}

			broken := append([]byte(nil), out.Bytes()...)

			broken[0] = 0
			if inspectImage(broken, raw) == nil {
				t.Fatal("corrupt magic accepted")
			}

			broken = append([]byte(nil), out.Bytes()...)
			ref := binary.BigEndian.Uint64(broken[65536:])
			broken[ref] = 0

			broken[ref+1] = 0
			if inspectImage(broken, raw) == nil {
				t.Fatal("corrupt refcount accepted")
			}
		})
	}
}
func fmtSize(n int) string { return fmt.Sprintf("%d", n) }
func TestLayoutBoundaries(t *testing.T) {
	for _, n := range []int64{512, 65536, 65536 + 512, 512 << 20, (512 << 20) + 512, 2 << 30, (2 << 30) + 512, maxRawSize} {
		g, err := layout(n)
		if err != nil {
			t.Fatal(err)
		}

		if g.refblocks*32768 < g.total || (g.refblocks-1)*32768 >= g.total || g.l1*8192 < g.data || (g.l1-1)*8192 >= g.data {
			t.Fatalf("invalid layout %d: %+v", n, g)
		}
	}

	for _, n := range []int64{-512, 0, 1, 511, 513, maxRawSize + 512} {
		if _, err := layout(n); err == nil {
			t.Fatalf("accepted size %d", n)
		}
	}

	a, err := layout(512 << 20)
	if err != nil {
		t.Fatal(err)
	}

	b, err := layout((512 << 20) + 512)
	if err != nil {
		t.Fatal(err)
	}

	if a.l1 != 1 || b.l1 != 2 {
		t.Fatalf("L2 boundary %+v %+v", a, b)
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

type stalledReader struct{}

func (stalledReader) Read([]byte) (int, error) { return 0, nil }
func TestInputOutputAndCancellationErrors(t *testing.T) {
	raw := bytes.Repeat([]byte{7}, 512)

	cases := []struct {
		name   string
		cancel bool
		r      io.Reader
		size   int64
		w      io.Writer
		want   error
	}{
		{"cancelled", true, bytes.NewReader(raw), 512, io.Discard, context.Canceled},
		{"short input", false, bytes.NewReader(raw[:511]), 512, io.Discard, io.ErrUnexpectedEOF},
		{"short write", false, bytes.NewReader(raw), 512, shortWriter{}, io.ErrShortWrite},
		{"stalled input", false, stalledReader{}, 512, io.Discard, io.ErrNoProgress},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			if tc.cancel {
				cancel()
			}

			if err := Encode(ctx, tc.r, tc.size, tc.w); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}

	if err := Encode(context.Background(), bytes.NewReader(append(raw, 1)), 512, io.Discard); err == nil {
		t.Fatal("trailing byte accepted")
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type metadataWriter struct {
	prefix []byte
	total  int64
	limit  int
}

func (w *metadataWriter) Write(p []byte) (int, error) {
	if len(w.prefix) < w.limit {
		n := w.limit - len(w.prefix)
		if n > len(p) {
			n = len(p)
		}

		w.prefix = append(w.prefix, p[:n]...)
	}

	w.total += int64(len(p))

	return len(p), nil
}

func TestStreamingL2AndRefcountBoundaries(t *testing.T) {
	for _, size := range []int64{(512 << 20) + 512, 2 << 30} {
		t.Run(fmtSize(int(size)), func(t *testing.T) {
			out := &metadataWriter{limit: 2 << 20}

			reader := io.LimitReader(zeroReader{}, size)
			if err := Encode(context.Background(), reader, size, out); err != nil {
				t.Fatal(err)
			}

			h := out.prefix
			u32 := func(n int) uint32 { return binary.BigEndian.Uint32(h[n : n+4]) }

			u64 := func(n int) uint64 { return binary.BigEndian.Uint64(h[n : n+8]) }
			if int64(u64(24)) != size || u32(36) < 2 || out.total%65536 != 0 || out.total <= size {
				t.Fatalf("incorrect streaming geometry for %d", size)
			}

			ref := u64(48)

			first := binary.BigEndian.Uint64(h[ref:])
			if first == 0 || binary.BigEndian.Uint16(h[first:]) != 1 {
				t.Fatal("first refblock missing")
			}

			if size == 2<<30 {
				second := binary.BigEndian.Uint64(h[ref+8:])
				if second == 0 || binary.BigEndian.Uint16(h[second:]) != 1 {
					t.Fatal("second refblock missing")
				}
			}

			l1 := u64(40)
			p0 := binary.BigEndian.Uint64(h[l1:]) &^ uint64(1<<63)

			p1 := binary.BigEndian.Uint64(h[l1+8:]) &^ uint64(1<<63)
			if p0 == 0 || p1 != p0+65536 {
				t.Fatal("second L2 table missing")
			}
		})
	}
}

type cancellingWriter struct {
	cancel context.CancelFunc
	writes int
}

func (w *cancellingWriter) Write(p []byte) (int, error) { w.writes++; w.cancel(); return len(p), nil }

func TestCancellationBetweenWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	w := &cancellingWriter{cancel: cancel}
	if err := Encode(ctx, bytes.NewReader(make([]byte, 512)), 512, w); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v", err)
	}

	if w.writes != 1 {
		t.Fatalf("writes after cancellation: %d", w.writes)
	}
}
