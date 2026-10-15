package packet

import (
	"go.uber.org/zap"
	"testing"
)

type fatalState struct{}

func (fatalState) UnrecoverableState() bool { return true }

func TestDispatchPreservesFatalStatePanic(t *testing.T) {
	reg := NewRegistry(zap.NewNop())
	reg.Register(1, []SessionState{StateInWorld}, func(any, *Reader) { panic(fatalState{}) })
	defer func() {
		if _, ok := recover().(fatalState); !ok {
			t.Fatal("fatal persistence state was swallowed")
		}
	}()
	_ = reg.Dispatch(nil, StateInWorld, []byte{1})
	t.Fatal("dispatch continued")
}

func TestDispatchStillRecoversOrdinaryPacketPanic(t *testing.T) {
	reg := NewRegistry(zap.NewNop())
	reg.Register(1, []SessionState{StateInWorld}, func(any, *Reader) { panic("bad packet") })
	if err := reg.Dispatch(nil, StateInWorld, []byte{1}); err == nil {
		t.Fatal("packet error missing")
	}
}
