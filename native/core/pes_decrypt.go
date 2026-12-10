package core

import (
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"io"
	"net/http"
	"strings"
)

// 阿里云点播私有加密（AliyunVoDEncryption）的 TS 分片：TS 包头、PAT/PMT、PES 头都是明文，
// 只有每个 PES 包的载荷按 AES-128-ECB 加密（每个 16 字节块独立解密，没有 CBC 链），
// 载荷末尾不足 16 字节的部分原样保留。用 CBC/IV=0 只会解对第一块，后续 AAC/H264 全是乱码，
// 播放器会报 Error decoding audio 或 Could not open codec。
// pesDecryptor 按包喂入，输出与输入逐字节等长，可以直接替换分片内容。

const pesPacketSize = 188

type pesPiece struct {
	pos int // 密文尾巴在 out 里的起始位置
	n   int
}

type pesStream struct {
	tail   []byte // 当前 PES 尚未凑满 16 字节的密文
	pieces []pesPiece
	open   bool
}

type pesDecryptor struct {
	block    cipher.Block
	streams  map[uint16]*pesStream
	out      []byte
	consumed int
	pending  []byte
	holds    []pesPiece
	passthru bool
	started  bool
}

func newPESDecryptor(key []byte) (*pesDecryptor, error) {
	if len(key) != 16 {
		return nil, errors.New("PES 密钥长度必须是 16 字节")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &pesDecryptor{block: block, streams: map[uint16]*pesStream{}}, nil
}

// push 喂入任意长度的分片数据。
func (d *pesDecryptor) push(data []byte) {
	if d.passthru {
		d.out = append(d.out, data...)
		return
	}
	if len(d.pending) > 0 {
		d.pending = append(d.pending, data...)
		data = d.pending
	}
	if !d.started && len(data) > 0 {
		d.started = true
		if data[0] != 0x47 {
			d.passthru = true
			d.out = append(d.out, data...)
			d.pending = d.pending[:0]
			return
		}
	}
	full := len(data) / pesPacketSize * pesPacketSize
	for offset := 0; offset < full; offset += pesPacketSize {
		d.feed(data[offset : offset+pesPacketSize])
	}
	rest := data[full:]
	d.pending = append(d.pending[:0], rest...)
}

func (d *pesDecryptor) feed(packet []byte) {
	if packet[0] != 0x47 {
		d.out = append(d.out, packet...)
		return
	}
	pid := uint16(packet[1]&0x1f)<<8 | uint16(packet[2])
	start := packet[1]&0x40 != 0
	control := packet[3] >> 4 & 3
	if control&1 == 0 {
		d.out = append(d.out, packet...)
		return
	}
	payload := 4
	if control&2 != 0 {
		payload += 1 + int(packet[4])
	}
	if payload >= pesPacketSize {
		d.out = append(d.out, packet...)
		return
	}
	stream := d.streams[pid]
	if stream == nil {
		stream = &pesStream{}
		d.streams[pid] = stream
	}
	if start {
		if stream.open {
			d.finish(stream)
		}
		stream.open = false
		if payload+9 <= pesPacketSize && packet[payload] == 0 && packet[payload+1] == 0 && packet[payload+2] == 1 {
			header := 9 + int(packet[payload+8])
			if payload+header <= pesPacketSize {
				stream.open = true
				stream.tail = stream.tail[:0]
				d.out = append(d.out, packet[:payload+header]...)
				d.payload(stream, packet[payload+header:])
				return
			}
		}
		d.out = append(d.out, packet[:payload]...)
		d.out = append(d.out, packet[payload:]...)
		return
	}
	d.out = append(d.out, packet[:payload]...)
	if stream.open {
		d.payload(stream, packet[payload:])
		return
	}
	d.out = append(d.out, packet[payload:]...)
}

func (d *pesDecryptor) payload(stream *pesStream, data []byte) {
	stream.tail = append(stream.tail, data...)
	blocks := len(stream.tail) / aes.BlockSize * aes.BlockSize
	covered := 0
	for _, piece := range stream.pieces {
		covered += piece.n
	}
	if blocks > 0 {
		plain := make([]byte, blocks)
		// 阿里云私有加密实际是逐块 AES-ECB：每个 16 字节块都独立用同一个密钥解密。
		// 旧实现用 CBC/IV=0，只有第一块正确，音频从第二块起就是乱码。
		for block := 0; block < blocks; block += aes.BlockSize {
			d.block.Decrypt(plain[block:block+aes.BlockSize], stream.tail[block:block+aes.BlockSize])
		}
		offset := 0
		for _, piece := range stream.pieces {
			copy(d.out[piece.pos:piece.pos+piece.n], plain[offset:offset+piece.n])
			offset += piece.n
		}
		d.dropHolds(stream.pieces)
		stream.pieces = stream.pieces[:0]
		covered = 0
		d.out = append(d.out, plain[offset:]...)
		rest := copy(stream.tail, stream.tail[blocks:])
		stream.tail = stream.tail[:rest]
	}
	// 还没凑满 16 字节的新密文先按原样占位，等同一个 PES 的后续包补齐后再回填明文。
	if len(stream.tail) > covered {
		piece := pesPiece{pos: len(d.out), n: len(stream.tail) - covered}
		stream.pieces = append(stream.pieces, piece)
		d.holds = append(d.holds, piece)
		d.out = append(d.out, stream.tail[covered:]...)
	}
}

func (d *pesDecryptor) dropHolds(pieces []pesPiece) {
	kept := d.holds[:0]
	for _, hold := range d.holds {
		found := false
		for _, piece := range pieces {
			if hold.pos == piece.pos && hold.n == piece.n {
				found = true
				break
			}
		}
		if !found {
			kept = append(kept, hold)
		}
	}
	d.holds = kept
}

// finish 结束当前 PES：尾巴不足 16 字节，按播放器的做法保持密文原样。
func (d *pesDecryptor) finish(stream *pesStream) {
	stream.open = false
	stream.tail = stream.tail[:0]
	d.dropHolds(stream.pieces)
	stream.pieces = stream.pieces[:0]
}

// flushable 返回当前可以安全输出的字节数：到最早一个等待补齐的占位为止。
func (d *pesDecryptor) flushable() int {
	limit := len(d.out)
	for _, hold := range d.holds {
		if hold.pos < limit {
			limit = hold.pos
		}
	}
	return limit
}

// finishAll 在输入结束时调用：剩余尾巴全部保持原样。
func (d *pesDecryptor) finishAll() {
	for _, stream := range d.streams {
		if stream.open {
			d.finish(stream)
		}
	}
	if len(d.pending) > 0 {
		d.out = append(d.out, d.pending...)
		d.pending = d.pending[:0]
	}
	d.holds = d.holds[:0]
}

// peek 返回可输出数据（不消费）。
func (d *pesDecryptor) peek() []byte {
	limit := d.flushable()
	return d.out[d.consumed:limit]
}

func (d *pesDecryptor) consume(n int) {
	d.consumed += n
	if d.consumed >= 1<<20 {
		rest := copy(d.out, d.out[d.consumed:])
		shift := d.consumed
		d.out = d.out[:rest]
		d.consumed = 0
		for i := range d.holds {
			d.holds[i].pos -= shift
		}
		for _, stream := range d.streams {
			for i := range stream.pieces {
				stream.pieces[i].pos -= shift
			}
		}
	}
}

type pesDecryptReader struct {
	source io.Reader
	dec    *pesDecryptor
	buf    []byte
	err    error
}

// nativeWholeBody 判断上游响应是不是从 0 字节开始的完整内容；PES 解密要整段处理，
// 中间起播的 Range 片段保持密文原样。
func nativeWholeBody(response *http.Response) bool {
	if response.StatusCode == http.StatusOK {
		return true
	}
	if response.StatusCode != http.StatusPartialContent {
		return false
	}
	value := response.Header.Get("Content-Range")
	if len(value) < 8 || !strings.HasPrefix(value, "bytes ") {
		return false
	}
	return value[6] == '0' && value[7] == '-'
}

func newPESDecryptReader(source io.Reader, key []byte) (*pesDecryptReader, error) {
	dec, err := newPESDecryptor(key)
	if err != nil {
		return nil, err
	}
	return &pesDecryptReader{source: source, dec: dec, buf: make([]byte, pesPacketSize*256)}, nil
}

func (r *pesDecryptReader) Read(p []byte) (int, error) {
	for len(r.dec.peek()) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		n, err := r.source.Read(r.buf)
		if n > 0 {
			r.dec.push(r.buf[:n])
		}
		if err == io.EOF {
			r.dec.finishAll()
			r.err = io.EOF
			continue
		}
		if err != nil {
			r.err = err
		}
	}
	data := r.dec.peek()
	if len(p) < len(data) {
		data = data[:len(p)]
	}
	copy(p, data)
	r.dec.consume(len(data))
	return len(data), nil
}
