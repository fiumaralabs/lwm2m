package coapws

import (
	"bytes"
	"testing"
)

func FuzzFromTCP(f *testing.F) {
	for _, seed := range [][]byte{
		nil, {0x00}, {0x00, 0x45}, {0x09, 0x45},
		{0xd0}, {0xd0, 0x00}, {0xe0, 0x00}, {0xf0, 0x00, 0x00, 0x00},
		{0xf0, 0xff, 0xff, 0xff, 0xff},
	} {
		f.Add(seed)
	}
	for _, size := range []int{12, 13, 268, 269, 65804, 65805} {
		msg := append([]byte{0x02, 0x45, 0xaa, 0xbb}, bytes.Repeat([]byte{0xff}, size)...)
		frame, err := ToTCP(msg)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(frame)
		f.Add(frame[:len(frame)-1])
		f.Add(append(bytes.Clone(frame), 0x99))
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		message, n, err := FromTCP(input)
		if err != nil || n == 0 {
			return
		}
		if n < 0 || n > len(input) {
			t.Fatalf("consumed %d bytes from %d", n, len(input))
		}
		out, err := ToTCP(message)
		if err != nil || !bytes.Equal(out, input[:n]) {
			t.Fatalf("re-encoding consumed frame: err=%v", err)
		}
	})
}

func FuzzToTCP(f *testing.F) {
	for _, seed := range [][]byte{
		nil, {0x00}, {0x00, 0x45}, {0x10, 0x45}, {0x09, 0x45},
		{0x02, 0x45, 0xaa}, {0x08, 0x45, 0, 1, 2, 3, 4, 5, 6, 7},
	} {
		f.Add(seed)
	}
	for _, size := range []int{12, 13, 268, 269, 65804, 65805} {
		f.Add(append([]byte{0x02, 0x45, 0xaa, 0xbb}, bytes.Repeat([]byte{0xff}, size)...))
	}
	f.Fuzz(func(t *testing.T, message []byte) {
		out, err := ToTCP(message)
		if err != nil {
			return
		}
		back, n, err := FromTCP(out)
		if err != nil || n != len(out) || !bytes.Equal(back, message) {
			t.Fatalf("round trip: consumed=%d want=%d err=%v", n, len(out), err)
		}
	})
}
