package persist

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// IndeterminateCommitError must escape packet panic recovery and stop the game
// loop without saving stale memory. Startup recovery then uses the DB outcome.
// Treating a lost COMMIT reply as rollback could refund an already committed bid.
type IndeterminateCommitError struct{ Cause error }

func (e *IndeterminateCommitError) Error() string {
	return fmt.Sprintf("economic COMMIT outcome unknown; stop without saving live state: %v", e.Cause)
}
func (e *IndeterminateCommitError) UnrecoverableState() bool { return true }

func commitEconomyTx(ctx context.Context, tx pgx.Tx) error {
	err := tx.Commit(ctx)
	if err == nil || errors.Is(err, pgx.ErrTxCommitRollback) {
		return err
	}
	var serverError *pgconn.PgError
	if errors.As(err, &serverError) && !strings.HasPrefix(serverError.Code, "08") && serverError.Code != "40003" {
		// An explicit server rejection (e.g. deferred constraint/serialization
		// failure) is different from a connection failure or unknown completion.
		return err
	}
	panic(&IndeterminateCommitError{Cause: err})
}
