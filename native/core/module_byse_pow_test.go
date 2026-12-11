package core

import "testing"

func TestBysePoWSolve(t *testing.T) {
	const nonce = "3b372ce896a65b468d3e4e1e9e6392cd"
	solution, err := bysePoWSolve(nonce, 16)
	if err != nil {
		t.Fatal(err)
	}
	if solution != "48817" {
		t.Fatalf("solution = %q, want 48817", solution)
	}
	if zeros := bysePowLeadingZeros(bysePowHash(nonce + ":" + solution)); zeros < 16 {
		t.Fatalf("leading zeros = %d, want >= 16", zeros)
	}
}
