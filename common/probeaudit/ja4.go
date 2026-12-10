package probeaudit

import (
	"github.com/lingulingo/tlsprint/hello"
	"github.com/lingulingo/tlsprint/ja4"
)

const ExampleOuterJA4 = "t13d1312h2_f57a46bbacb6_e5728521abd4"
const ExampleInnerJA4 = "t13d4312h1_c7886603b240_b26ce05bbdd6"

// MatchInnerJA4 examines only the bytes already buffered by the existing
// sniffer. Incomplete, fragmented or malformed ClientHellos do not match.
func MatchInnerJA4(payload []byte) bool {
	return matchInnerJA4(payload, ExampleInnerJA4)
}

func matchInnerJA4(payload []byte, expected string) bool {
	fingerprint, ok := InnerJA4(payload)
	return ok && fingerprint == expected
}

// InnerJA4 only reads a complete ClientHello already in the sniffer buffer.
func InnerJA4(payload []byte) (string, bool) {
	if len(payload) < 5 || payload[0] != 0x16 {
		return "", false
	}
	ch, _, err := hello.ParseRecord(payload)
	if err != nil {
		return "", false
	}
	fingerprint, err := ja4.Compute(ch)
	if err != nil {
		return "", false
	}
	return fingerprint.String(), true
}
