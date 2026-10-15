package persist

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/l1jgo/server/internal/world"
)

type commitReplyTx struct {
	pgx.Tx
	reply error
}

func TestInventoryExitFailureCannotReturnToCharacterSelection(t *testing.T) {
	defer func() {
		p := recover()
		err, ok := p.(*InventoryExitError)
		if !ok || err.CharID != 101 || !err.UnrecoverableState() {
			t.Fatalf("expected fatal inventory exit failure, got %v", p)
		}
	}()
	// Missing live inventory fails before DB access, exercising the same exit
	// guard used by disconnect and character selection for all save errors.
	(&ItemRepo{}).SavePlayerInventoryOnExit(context.Background(), &world.PlayerInfo{CharID: 101})
	t.Fatal("returned after losing the character's authoritative inventory")
}

func (tx commitReplyTx) Commit(context.Context) error { return tx.reply }

func TestEconomyCommitDistinguishesRollbackFromUnknownOutcome(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		fatal bool
	}{
		{"committed", nil, false},
		{"rolled back", pgx.ErrTxCommitRollback, false},
		{"constraint", &pgconn.PgError{Code: "23514"}, false},
		{"serialization", &pgconn.PgError{Code: "40001"}, false},
		{"lost reply", io.EOF, true},
		{"timeout", context.DeadlineExceeded, true},
		{"unknown completion", &pgconn.PgError{Code: "40003"}, true},
		{"connection failure", &pgconn.PgError{Code: "08007"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				p := recover()
				if tc.fatal {
					if e, ok := p.(*IndeterminateCommitError); !ok || !errors.Is(e.Cause, tc.err) {
						t.Fatalf("expected fatal commit outcome, got %v", p)
					}
				} else if p != nil {
					t.Fatalf("unexpected panic: %v", p)
				}
			}()
			err := commitEconomyTx(context.Background(), commitReplyTx{reply: tc.err})
			if tc.fatal {
				t.Fatal("continued after uncertain commit")
			}
			if !errors.Is(err, tc.err) {
				t.Fatalf("got %v want %v", err, tc.err)
			}
		})
	}
}
