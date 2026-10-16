package net

import (
	"bytes"
	"encoding/binary"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"testing"
)

func TestEncryptFramePreservesPayloadAndCipherSequence(t *testing.T) {
	const seed = int32(123456)
	s := &Session{cipher: NewCipher(seed), log: zap.NewNop()}
	reference := NewCipher(seed)
	for _, original := range [][]byte{{1, 2, 3, 4, 5}, {9}, {}, bytes.Repeat([]byte{17}, 500)} {
		data := bytes.Clone(original)
		want := bytes.Clone(original)
		reference.Encrypt(want)
		got := s.encryptFrame(data)
		if int(binary.LittleEndian.Uint16(got[:2])) != len(original)+2 || !bytes.Equal(got[2:], want) {
			t.Fatalf("invalid encrypted frame: %x", got)
		}
		if !bytes.Equal(data, original) {
			t.Fatal("shared outbound payload mutated")
		}
	}
}

func TestEncryptFrameDebugLogging(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		level := zap.InfoLevel
		if enabled {
			level = zap.DebugLevel
		}
		core, observed := observer.New(level)
		s := &Session{cipher: NewCipher(42), log: zap.New(core)}
		s.encryptFrame([]byte{0xa1, 1, 2, 3})
		if enabled {
			logs := observed.All()
			if len(logs) != 1 || logs[0].Message != "TX" || logs[0].ContextMap()["op"] != "0xA1(161)" || logs[0].ContextMap()["len"] != int64(4) {
				t.Fatalf("debug fields changed: %+v", logs)
			}
		} else if observed.Len() != 0 {
			t.Fatal("disabled debug emitted")
		}
	}
}

var benchmarkFrame []byte

func BenchmarkEncryptFrame(b *testing.B) {
	s := &Session{cipher: NewCipher(42), log: zap.NewNop()}
	data := bytes.Repeat([]byte{0xa1}, 48)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		benchmarkFrame = s.encryptFrame(data)
	}
}
