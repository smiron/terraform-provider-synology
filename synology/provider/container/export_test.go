package container

import (
	"testing"
	"time"
)

// Exports for the tests in package container_test.

// ShortImagePulls makes pulls poll every interval and give up after limit,
// until the test ends.
func ShortImagePulls(t *testing.T, interval, limit time.Duration) {
	t.Helper()
	wasInterval, wasLimit := imagePollInterval, imagePullLimit
	imagePollInterval, imagePullLimit = interval, limit
	t.Cleanup(func() { imagePollInterval, imagePullLimit = wasInterval, wasLimit })
}
