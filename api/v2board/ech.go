package panel

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
)

// Validate the panel's single X25519 key before accepting the node ETag.
func (t TlsSettings) validateECH() error {
	invalid := errors.New("invalid custom ECH key or config")
	var encoded string
	if json.Unmarshal(t.ECHConfig, &encoded) != nil {
		var list []string
		if json.Unmarshal(t.ECHConfig, &list) != nil || len(list) != 1 {
			return invalid
		}
		encoded = list[0]
	}
	k, err := base64.StdEncoding.DecodeString(t.ECHKey)
	if err != nil || len(k) < 36 || binary.BigEndian.Uint16(k) != 32 {
		return invalid
	}
	configs, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(configs) < 48 || !bytes.Equal(k[34:], configs) || int(binary.BigEndian.Uint16(configs)) != len(configs)-2 {
		return invalid
	}
	cfg := configs[2:]
	if binary.BigEndian.Uint16(cfg) != 0xfe0d || int(binary.BigEndian.Uint16(cfg[2:])) != len(cfg)-4 || binary.BigEndian.Uint16(cfg[5:]) != 32 || binary.BigEndian.Uint16(cfg[7:]) != 32 {
		return invalid
	}
	priv, err := ecdh.X25519().NewPrivateKey(k[2:34])
	if err != nil || !bytes.Equal(priv.PublicKey().Bytes(), cfg[9:41]) {
		return invalid
	}
	suites := int(binary.BigEndian.Uint16(cfg[41:]))
	if suites == 0 || suites%4 != 0 || len(cfg) < 47+suites {
		return invalid
	}
	name := int(cfg[44+suites])
	end := 45 + suites + name
	if name == 0 || end+2 > len(cfg) || end+2+int(binary.BigEndian.Uint16(cfg[end:])) != len(cfg) {
		return invalid
	}
	return nil
}
