package event

import "testing"

func TestAddressTopicMayCarryTronPrefix(t *testing.T) {
	topic := make([]byte, 32)
	topic[11] = 0x41
	if !canonicalTopic(topic, "address") {
		t.Fatal("0x41-prefixed address topic rejected")
	}
	topic[11] = 0x42
	if canonicalTopic(topic, "address") {
		t.Fatal("dirty address topic accepted")
	}
}
