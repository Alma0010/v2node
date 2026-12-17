package format

import (
	"fmt"
	"strings"
	"testing"
)

var sink string

func TestTags(t *testing.T) {
	for _, tag := range []string{"", "a|b", "%s", string([]byte{255}), strings.Repeat("t", 2048)} {
		for _, id := range []string{"", "0", "user|node", "12345678-abcd-4096-abcd-112233445566"} {
			if UserTag(tag, id) != fmt.Sprintf("%s|%s", tag, id) {
				t.Fatal("tag changed")
			}
		}
	}
}
func BenchmarkUserTag(b *testing.B) {
	tag := "[https://test.invalid]-vless:52"
	id := "12345678-abcd-4096-abcd-112233445566"
	b.ReportAllocs()
	for b.Loop() {
		sink = UserTag(tag, id)
	}
}
