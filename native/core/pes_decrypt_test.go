package core

import (
	"bytes"
	"crypto/aes"
	"errors"
	"io"
	"math/rand"
	"testing"
)

// 按阿里云私有加密的方式生成测试分片：明文 PES 载荷逐 16 字节块做 AES-128-ECB（尾巴保留），
// 再切进 TS 包，相邻 PES 的包交错，覆盖跨包分块与不足 16 字节的尾巴。
func buildEncryptedTS(rnd *rand.Rand, key []byte) (plain []byte, sealed []byte, tailBytes int) {
	block, _ := aes.NewCipher(key)
	type pes struct {
		pid  uint16
		sid  byte
		data []byte
	}
	var list []pes
	for i := 0; i < 40; i++ {
		pid, sid := uint16(256), byte(0xe0)
		if i%2 == 1 {
			pid, sid = 257, 0xc0
		}
		list = append(list, pes{pid: pid, sid: sid, data: randomBytes(rnd, 20+rnd.Intn(600))})
	}
	type packets struct {
		plain  [][]byte
		sealed [][]byte
	}
	build := func(item pes) packets {
		header := 9 + rnd.Intn(3)
		pesHeader := make([]byte, header)
		pesHeader[2], pesHeader[3], pesHeader[8] = 1, item.sid, byte(header-9)
		sealedData := append([]byte(nil), item.data...)
		blocks := len(item.data) / aes.BlockSize * aes.BlockSize
		for offset := 0; offset < blocks; offset += aes.BlockSize {
			block.Encrypt(sealedData[offset:offset+aes.BlockSize], sealedData[offset:offset+aes.BlockSize])
		}
		tailBytes += len(item.data) - blocks
		return packets{
			plain:  packetize(item.pid, pesHeader, item.data),
			sealed: packetize(item.pid, pesHeader, sealedData),
		}
	}
	for i := 0; i < len(list); i += 2 {
		a := build(list[i])
		b := a
		if i+1 < len(list) {
			b = build(list[i+1])
		}
		for j := 0; j < len(a.plain) || j < len(b.plain); j++ {
			if j < len(a.plain) {
				plain, sealed = append(plain, a.plain[j]...), append(sealed, a.sealed[j]...)
			}
			if j < len(b.plain) {
				plain, sealed = append(plain, b.plain[j]...), append(sealed, b.sealed[j]...)
			}
		}
	}
	return plain, sealed, tailBytes
}

// packetize 把 PES 头 + 载荷切成 188 字节的 TS 包，首个包带 PUSI，最后一个包用自适应字段填充。
func packetize(pid uint16, header []byte, body []byte) [][]byte {
	var out [][]byte
	data := append(append([]byte(nil), header...), body...)
	for len(data) > 0 {
		packet := make([]byte, pesPacketSize)
		packet[0] = 0x47
		packet[1] = byte(pid>>8) & 0x1f
		packet[2] = byte(pid)
		packet[3] = 0x10
		payload := 4
		if len(out) == 0 {
			packet[1] |= 0x40
		}
		n := pesPacketSize - payload
		if len(data) < n {
			stuff := n - len(data)
			packet[3] = 0x30
			packet[4] = byte(stuff - 1)
			for k := 0; k < stuff-1; k++ {
				packet[5+k] = 0xff
			}
			payload = 4 + stuff
			n = len(data)
		}
		copy(packet[payload:], data[:n])
		out = append(out, packet)
		data = data[n:]
	}
	return out
}

func randomBytes(rnd *rand.Rand, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte(rnd.Intn(256))
	}
	return out
}

func TestPESDecryptorRoundTrip(t *testing.T) {
	rnd := rand.New(rand.NewSource(7))
	key := []byte("0123456789abcdef")
	plain, sealed, tails := buildEncryptedTS(rnd, key)
	if bytes.Equal(plain, sealed) {
		t.Fatal("加密后内容没有变化")
	}
	reader, err := newPESDecryptReader(bytes.NewReader(sealed), key)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	buf := make([]byte, 777)
	for {
		n, err := reader.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			if !errors.Is(err, io.EOF) {
				t.Fatal(err)
			}
			break
		}
	}
	if out.Len() != len(plain) {
		t.Fatalf("长度不一致：%d != %d", out.Len(), len(plain))
	}
	mismatch := 0
	for i := range plain {
		if plain[i] != out.Bytes()[i] {
			mismatch++
		}
	}
	// 尾巴不足 16 字节的部分在加密时原样保留，所以整段都应逐字节还原
	if mismatch != 0 {
		t.Fatalf("不一致字节数 %d", mismatch)
	}
	_ = tails
}

func TestPESDecryptorPassthrough(t *testing.T) {
	dec, _ := newPESDecryptor([]byte("0123456789abcdef"))
	data := randomBytes(rand.New(rand.NewSource(3)), 188*3+17)
	dec.push(data)
	dec.finishAll()
	if !bytes.Equal(dec.peek(), data) {
		t.Fatal("非 TS 内容应原样透传")
	}
}
