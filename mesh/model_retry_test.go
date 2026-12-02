package mesh

import (
	"context"
	"errors"
	"testing"

	"github.com/shubolab/superagent/internal/contract"
)

type rejectedStreamTransport struct {
	MeshTransport
	stream MeshStream
}

func (m rejectedStreamTransport) OpenStream(context.Context, MeshRequest) (MeshStream, error) {
	return m.stream, contract.ErrModelOverloaded
}

func TestOpenModelPreservesStreamOnRejection(t *testing.T) {
	inner := &streamStub[MeshFrame]{}
	stream, err := OpenModel(t.Context(), rejectedStreamTransport{stream: inner}, "owner", contract.ModelRequest{})
	if stream == nil || !errors.Is(err, contract.ErrModelOverloaded) {
		t.Fatalf("stream=%v err=%v", stream, err)
	}
	if err := stream.Close(); err != nil || !inner.closed {
		t.Fatalf("rejected stream not closed: %v", err)
	}
}
