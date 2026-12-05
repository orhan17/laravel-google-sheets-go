package sheets

import "time"

// SetRefreshTimeout changes how long a refresh of a user's token may take,
// and returns a function that restores it.
func SetRefreshTimeout(timeout time.Duration) (restore func()) {
	before := refreshTimeout
	refreshTimeout = timeout

	return func() { refreshTimeout = before }
}

// RefreshTimeout is how long a refresh of a user's token may take.
func RefreshTimeout() time.Duration { return refreshTimeout }
