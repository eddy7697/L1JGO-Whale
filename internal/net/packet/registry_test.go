package packet

import (
	"go.uber.org/zap"
	"testing"
	"time"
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

func TestDispatchTimingPreservesValidationAndRecovery(t *testing.T) {
	reg := NewRegistry(zap.NewNop())
	runs, observed := 0, 0
	reg.Register(17, []SessionState{StateInWorld}, func(any, *Reader) { runs++ })
	reg.ObserveDispatch = func(opcode byte, state SessionState, elapsed time.Duration) {
		observed++
		if opcode != 17 || state != StateInWorld || elapsed < 0 {
			t.Fatalf("wrong timing metadata %d %v %v", opcode, state, elapsed)
		}
	}
	if err := reg.Dispatch(nil, StateInWorld, []byte{17}); err != nil || runs != 1 || observed != 1 {
		t.Fatalf("valid dispatch: err=%v runs=%d observations=%d", err, runs, observed)
	}
	if err := reg.Dispatch(nil, StateAuthenticated, []byte{17}); err == nil || runs != 1 || observed != 1 {
		t.Fatal("timing bypassed state validation")
	}
	_ = reg.Dispatch(nil, StateInWorld, []byte{255})
	_ = reg.Dispatch(nil, StateInWorld, nil)
	if observed != 1 {
		t.Fatal("unhandled packet generated handler timing")
	}
	reg.Register(17, []SessionState{StateInWorld}, func(any, *Reader) { panic("bad packet") })
	if err := reg.Dispatch(nil, StateInWorld, []byte{17}); err == nil || observed != 2 {
		t.Fatal("ordinary panic or its timing was lost")
	}
	reg.ObserveDispatch = nil
	reg.Register(17, []SessionState{StateInWorld}, func(any, *Reader) { runs++ })
	if err := reg.Dispatch(nil, StateInWorld, []byte{17}); err != nil || runs != 2 || observed != 2 {
		t.Fatal("disabled timing changed dispatch")
	}
}
