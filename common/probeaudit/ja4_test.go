package probeaudit

import (
	"testing"
	"time"

	"github.com/lingulingo/tlsprint/hello"
	"github.com/lingulingo/tlsprint/iana"
)

func TestInnerJA4UsesCompleteExistingTLSRecord(t *testing.T) {
	ch := &hello.ClientHello{
		LegacyVersion: 0x0303,
		CipherSuites: []uint16{0x1301, 0x1302, 0x1303, 0xc02b, 0xc02f, 0xc02c, 0xc030,
			0xcca9, 0xcca8, 0xc013, 0xc014, 0x009c, 0x009d, 0x002f, 0x0035},
		CompressionMethods: []byte{0},
	}
	for _, typ := range []uint16{0x001b, 0x0000, 0x0033, 0x0010, 0x4469, 0x0017, 0x002d, 0x000d,
		0x0005, 0x0023, 0x0012, 0x002b, 0xff01, 0x000b, 0x000a, 0x0015} {
		var data []byte
		switch typ {
		case iana.ExtALPN:
			data = hello.EncodeALPN([]string{"h2"})
		case iana.ExtSupportedVersions:
			data = hello.EncodeSupportedVersions([]uint16{0x0304, 0x0303})
		case iana.ExtSignatureAlgorithms:
			data = hello.EncodeSignatureAlgorithms([]uint16{0x0403, 0x0804, 0x0401, 0x0503, 0x0805, 0x0501, 0x0806, 0x0601})
		}
		ch.Extensions = append(ch.Extensions, hello.Extension{Type: typ, Data: data})
	}
	record, err := ch.MarshalRecord(0x0303)
	if err != nil {
		t.Fatal(err)
	}
	const expected = "t13d1516h2_8daaf6152771_e5627efa2ab1"
	if !matchInnerJA4(record, expected) || MatchInnerJA4(record) {
		t.Fatal("standard JA4 vector was not matched exactly")
	}
	for i := 0; i < len(record); i++ {
		if matchInnerJA4(record[:i], expected) {
			t.Fatalf("incomplete record matched at %d", i)
		}
	}
	for i := range record {
		mutated := append([]byte(nil), record...)
		mutated[i] ^= 0xff
		_ = matchInnerJA4(mutated, expected)
	}
}

func TestTripleFingerprintMetadataOnlyIsBoundedAndDeduplicated(t *testing.T) {
	c, err := New(2)
	if err != nil {
		t.Fatal(err)
	}
	meta := Metadata{TLSConnectionID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", TLSHelloHash: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", ClientName: "present", AnyTLS0011: true, OuterJA4Match: true, InnerJA4Match: true}
	c.ObserveFingerprint(7, "192.0.2.1", time.Now(), meta)
	c.ObserveFingerprint(7, "192.0.2.1", time.Now(), meta)
	got := c.Snapshot(0)
	if len(got) != 1 || got[0].Target != "" || got[0].DestinationIP != "" || !got[0].Metadata.TripleMatch() {
		t.Fatalf("unexpected fingerprint-only evidence: %+v", got)
	}
	meta.TLSConnectionID = "cccccccccccccccccccccccccccccccc"
	meta.InnerJA4Match = false
	c.ObserveFingerprint(7, "192.0.2.1", time.Now(), meta)
	if len(c.Snapshot(0)) != 1 {
		t.Fatal("partial signal produced a metadata-only sample")
	}
}
