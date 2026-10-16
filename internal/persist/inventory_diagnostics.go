package persist

import "time"

// InventoryPhaseObserver receives bounded phase names and elapsed times only.
// It must be cheap and must not mutate database or game state. ItemRepo invokes
// it synchronously on its caller; the game server owns it on the game loop.
type InventoryPhaseObserver func(name string, elapsed time.Duration)

// Timing must not change an error or suppress an uncertain-commit panic.
func observeInventoryPhase(observer InventoryPhaseObserver, name string, operation func() error) error {
	if observer == nil {
		return operation()
	}
	started := time.Now()
	defer func() { observer(name, time.Since(started)) }()
	return operation()
}
