package persist

import (
	"context"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/l1jgo/server/internal/world"
)

type inventoryTimingBatch struct {
	pgx.BatchResults
	err error
}

func (b inventoryTimingBatch) Close() error { return b.err }

type inventoryTimingTx struct {
	pgx.Tx
	batchErr, checkpointErr error
	checkpoints             int
}

func (tx *inventoryTimingTx) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return inventoryTimingBatch{err: tx.batchErr}
}

func (tx *inventoryTimingTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	tx.checkpoints++
	return pgconn.CommandTag{}, tx.checkpointErr
}

func TestInventoryPhaseTimingPreservesCheckpointBoundary(t *testing.T) {
	failed := errors.New("replacement failed")
	for _, tc := range []struct {
		name          string
		batchErr      error
		checkpointErr error
		wantPhases    []string
		checkpoints   int
	}{
		{"success", nil, nil, []string{"test.batch", "test.checkpoint"}, 1},
		{"batch failure", failed, nil, []string{"test.batch"}, 0},
		{"checkpoint failure", nil, failed, []string{"test.batch", "test.checkpoint"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &inventoryTimingTx{batchErr: tc.batchErr, checkpointErr: tc.checkpointErr}
			var phases []string
			observer := func(name string, elapsed time.Duration) {
				if elapsed < 0 {
					t.Fatal("negative duration")
				}
				phases = append(phases, name)
			}
			err := saveInventoryTxObserved(context.Background(), tx, 17, world.NewInventory(), nil, observer, "test")
			wantErr := tc.batchErr
			if wantErr == nil {
				wantErr = tc.checkpointErr
			}
			if !errors.Is(err, wantErr) || tx.checkpoints != tc.checkpoints || !reflect.DeepEqual(phases, tc.wantPhases) {
				t.Fatalf("error=%v checkpoints=%d phases=%v", err, tx.checkpoints, phases)
			}
		})
	}
}

func TestInventoryTimingCannotSuppressIndeterminateCommit(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "disabled", true: "enabled"}[enabled], func(t *testing.T) {
			calls := 0
			var observer InventoryPhaseObserver
			if enabled {
				observer = func(string, time.Duration) { calls++ }
			}
			defer func() {
				e, ok := recover().(*IndeterminateCommitError)
				if !ok || !errors.Is(e.Cause, io.EOF) {
					t.Fatalf("uncertain commit did not remain fatal: %v", e)
				}
				wantCalls := 0
				if enabled {
					wantCalls = 1
				}
				if calls != wantCalls {
					t.Fatalf("observations=%d want=%d", calls, wantCalls)
				}
			}()
			_ = observeInventoryPhase(observer, "inventory.mutation.commit", func() error {
				return commitEconomyTx(context.Background(), commitReplyTx{reply: io.EOF})
			})
			t.Fatal("returned after uncertain commit")
		})
	}
}
