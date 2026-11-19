package sync

import (
	"bytes"
	"testing"

	"sync-engine/internal/protocol"
)

// rawClient accepts pre-encoded bytes, like the real *Client.
type rawClient struct {
	*fakeRoomClient
	raw [][]byte
}

func (r *rawClient) EnqueueEncoded(data []byte) bool {
	r.raw = append(r.raw, data)
	return !r.enqueueFails
}

func sampleEnvelope() protocol.Envelope {
	env, _ := protocol.NewCursorEnvelope("doc", "c", protocol.CursorUpdatePayload{AfterElementIDClient: 1, AfterElementIDCounter: 2})
	return env
}

func TestSharedEnvelope_EncodesOnceAndSharesTheSameBytes(t *testing.T) {
	env := sampleEnvelope()
	want, _ := protocol.Encode(env)
	a, b := &rawClient{fakeRoomClient: newFakeRoomClient("a")}, &rawClient{fakeRoomClient: newFakeRoomClient("b")}
	shared := &sharedEnvelope{env: env}

	if !shared.deliver(a) || !shared.deliver(b) {
		t.Fatal("delivery to healthy clients failed")
	}
	if len(a.raw) != 1 || len(b.raw) != 1 || !bytes.Equal(a.raw[0], want) || !bytes.Equal(b.raw[0], want) {
		t.Fatalf("recipients did not receive the encoded envelope: %q %q want %q", a.raw, b.raw, want)
	}
	if &a.raw[0][0] != &b.raw[0][0] {
		t.Error("each client got its own copy: the envelope was encoded more than once")
	}
	if len(a.received()) != 0 || len(b.received()) != 0 {
		t.Error("a client that takes encoded bytes was also handed the envelope")
	}
}

func TestSharedEnvelope_FallsBackToEnqueueForClientsWithoutTheCapability(t *testing.T) {
	plain := newFakeRoomClient("plain")
	shared := &sharedEnvelope{env: sampleEnvelope()}
	if !shared.deliver(plain) {
		t.Fatal("delivery failed")
	}
	if got := plain.received(); len(got) != 1 || got[0].Type != protocol.TypeCursorUpdate {
		t.Errorf("plain client received %+v", got)
	}
	if shared.encoded {
		t.Error("the envelope was encoded although no recipient wanted bytes")
	}
}

func TestSharedEnvelope_ReportsAFullClientAsNotDelivered(t *testing.T) {
	full := &rawClient{fakeRoomClient: newFakeRoomClient("full")}
	full.enqueueFails = true
	if (&sharedEnvelope{env: sampleEnvelope()}).deliver(full) {
		t.Error("a client that refused the message was reported as delivered")
	}
}

func TestSharedEnvelope_AnEnvelopeThatCannotBeEncodedFallsBack(t *testing.T) {
	bad := protocol.Envelope{Type: protocol.TypeCursorUpdate, Payload: []byte("{not json")}
	raw := &rawClient{fakeRoomClient: newFakeRoomClient("raw")}
	shared := &sharedEnvelope{env: bad}
	shared.deliver(raw)
	if len(raw.raw) != 0 {
		t.Error("bytes were delivered for an envelope that failed to encode")
	}
	if len(raw.received()) != 1 {
		t.Error("the client was not offered the envelope through Enqueue instead")
	}
}
