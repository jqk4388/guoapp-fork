package core

import (
	"errors"
	"math/bits"
	"strconv"
)

const (
	bysePowMaxDifficulty = 24
	bysePowMaxSolution   = 1 << 22
)

func bysePoWSolve(nonce string, difficulty int) (string, error) {
	if difficulty < 1 || difficulty > bysePowMaxDifficulty {
		return "", errors.New("PoW 难度无效")
	}
	prefix := nonce + ":"
	for solution := 0; solution <= bysePowMaxSolution; solution++ {
		if bysePowLeadingZeros(bysePowHash(prefix+strconv.Itoa(solution))) >= difficulty {
			return strconv.Itoa(solution), nil
		}
	}
	return "", errors.New("PoW 未在限定次数内找到解")
}

func bysePowHash(data string) [8]uint32 {
	state := [4]uint32{1779033703, 3144134277, 1013904242, 2773480762}
	rotate := func(value uint32, count uint) uint32 {
		return bits.RotateLeft32(value, int(count))
	}
	round := func() {
		state[0] = state[0] + state[1]
		state[3] = rotate(state[3]^state[0], 16)
		state[2] = state[2] + state[3]
		state[1] = rotate(state[1]^state[2], 12)
		state[0] = state[0] + state[1]
		state[3] = rotate(state[3]^state[0], 8)
		state[2] = state[2] + state[3]
		state[1] = rotate(state[1]^state[2], 7)
	}
	for index := 0; index < len(data); index++ {
		state[0] = state[0] + uint32(data[index])
		state[0] = rotate(state[0], 7)
		round()
	}
	for index := 0; index < 8; index++ {
		round()
	}
	var pool [512]uint32
	for index := 0; index < 512; index++ {
		round()
		pool[index] = state[0] ^ state[2]
	}
	for pass := 0; pass < 2; pass++ {
		for index := 0; index < 512; index++ {
			other := pool[index] & 511
			value := pool[index] + pool[other]
			value = rotate(value, 13)
			value = value ^ (pool[(index+1)&511] * 2654435761)
			pool[index] = value
			state[0] = state[0] ^ value
			round()
		}
	}
	var digest [8]uint32
	for index := 0; index < 8; index++ {
		round()
		value := state[0]
		for offset := 0; offset < 64; offset++ {
			entry := pool[index*64+offset]
			value = value + entry
			value = rotate(value, 5)
			value = value ^ (entry * 2246822519)
		}
		digest[index] = value ^ state[2]
	}
	return digest
}

func bysePowLeadingZeros(digest [8]uint32) int {
	total := 0
	for _, value := range digest {
		if value == 0 {
			total += 32
			continue
		}
		return total + bits.LeadingZeros32(value)
	}
	return total
}
