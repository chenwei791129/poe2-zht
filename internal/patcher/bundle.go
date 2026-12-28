package patcher

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

const bundleHeaderSize = 60

var le = binary.LittleEndian

type bundleHeader struct {
	uncompressedSize int
	compressor       uint32
	unk10            uint32
	chunkCount       int
	chunkSize        int
	payloadOffset    int
}

// bundleFormat holds the header fields a re-encoded bundle inherits from the original.
type bundleFormat struct {
	chunkSize  int
	compressor uint32
	unk10      uint32
	codec      byte
}

func parseBundleHeader(b []byte) (bundleHeader, error) {
	if len(b) < bundleHeaderSize {
		return bundleHeader{}, fmt.Errorf("Bundle too short for header (%d bytes)", len(b))
	}
	h := bundleHeader{
		uncompressedSize: int(le.Uint32(b)),
		compressor:       le.Uint32(b[12:]),
		unk10:            le.Uint32(b[16:]),
		chunkCount:       int(le.Uint32(b[36:])),
		chunkSize:        int(le.Uint32(b[40:])),
	}
	compressedSize, headSize := int(le.Uint32(b[4:])), int(le.Uint32(b[8:]))
	h.payloadOffset = bundleHeaderSize + h.chunkCount*4

	if h.uncompressedSize == 0 || h.chunkSize == 0 {
		return h, fmt.Errorf("Invalid bundle dimensions (size=%d, chunkSize=%d)", h.uncompressedSize, h.chunkSize)
	}
	if want := ceilDiv(h.uncompressedSize, h.chunkSize); h.chunkCount != want {
		return h, fmt.Errorf("Bundle chunk count mismatch (expected %d, got %d)", want, h.chunkCount)
	}
	if h.payloadOffset != 12+headSize {
		return h, fmt.Errorf("Bundle header size mismatch (headSize=%d, chunkCount=%d)", headSize, h.chunkCount)
	}
	if h.payloadOffset+compressedSize != len(b) {
		return h, fmt.Errorf("Bundle length mismatch (expected %d, got %d)", h.payloadOffset+compressedSize, len(b))
	}
	if le.Uint64(b[20:]) != uint64(h.uncompressedSize) || le.Uint64(b[28:]) != uint64(compressedSize) {
		return h, errors.New("Bundle 32-bit and 64-bit size fields disagree")
	}
	return h, nil
}

func decodeBundle(b []byte) ([]byte, bundleFormat, error) {
	h, err := parseBundleHeader(b)
	if err != nil {
		return nil, bundleFormat{}, err
	}
	format := bundleFormat{chunkSize: h.chunkSize, compressor: h.compressor, unk10: h.unk10}
	decoded := make([]byte, h.uncompressedSize)
	input := h.payloadOffset
	for chunk := range h.chunkCount {
		packed := int(le.Uint32(b[bundleHeaderSize+chunk*4:]))
		if packed < 2 || input+packed > len(b) {
			return nil, format, fmt.Errorf("Invalid compressed chunk %d size (%d)", chunk, packed)
		}
		block := b[input : input+packed]
		if chunk == 0 {
			format.codec = block[1] & 0x7f
		}
		start := chunk * h.chunkSize
		end := min(start+h.chunkSize, h.uncompressedSize)
		if err := decompressOodle(block, decoded[start:end]); err != nil {
			return nil, format, fmt.Errorf("chunk %d: %w", chunk, err)
		}
		input += packed
	}
	if input != len(b) {
		return nil, format, errors.New("Mismatched bundle decoded byte count")
	}
	return decoded, format, nil
}

// encodeRawBundle stores payload as uncompressed Oodle blocks, so no proprietary encoder is needed.
func encodeRawBundle(payload []byte, format bundleFormat) ([]byte, error) {
	if len(payload) == 0 || len(payload) > math.MaxUint32 {
		return nil, fmt.Errorf("Unsupported bundle uncompressed size: %d", len(payload))
	}
	if format.chunkSize <= 0 || format.chunkSize > math.MaxUint32 {
		return nil, fmt.Errorf("Invalid bundle chunk size: %d", format.chunkSize)
	}
	chunkCount := ceilDiv(len(payload), format.chunkSize)
	compressedSize := len(payload) + chunkCount*2
	if compressedSize > math.MaxUint32 {
		return nil, fmt.Errorf("Encoded bundle exceeds 32-bit size limit (%d)", compressedSize)
	}

	payloadOffset := bundleHeaderSize + chunkCount*4
	out := make([]byte, payloadOffset, payloadOffset+compressedSize)
	le.PutUint32(out, uint32(len(payload)))
	le.PutUint32(out[4:], uint32(compressedSize))
	le.PutUint32(out[8:], uint32(payloadOffset-12)) // header size excludes the first three fields
	le.PutUint32(out[12:], format.compressor)
	le.PutUint32(out[16:], format.unk10)
	le.PutUint64(out[20:], uint64(len(payload)))
	le.PutUint64(out[28:], uint64(compressedSize))
	le.PutUint32(out[36:], uint32(chunkCount))
	le.PutUint32(out[40:], uint32(format.chunkSize))

	roundTrip := make([]byte, min(format.chunkSize, len(payload)))
	for chunk := range chunkCount {
		start := chunk * format.chunkSize
		raw := payload[start:min(start+format.chunkSize, len(payload))]
		blockStart := len(out)
		out = append(out, 0xcc, format.codec&0x7f)
		out = append(out, raw...)
		le.PutUint32(out[bundleHeaderSize+chunk*4:], uint32(len(raw)+2))
		if err := decompressOodle(out[blockStart:], roundTrip[:len(raw)]); err != nil {
			return nil, err
		}
		if !bytes.Equal(raw, roundTrip[:len(raw)]) {
			return nil, errors.New("Raw Oodle block round-trip verification failed")
		}
	}
	return out, nil
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }
