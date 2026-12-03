//go:build !linux

package resource

import (
	"errors"
	"time"
)

var errPlatform = errors.New("resource loads require Linux; run the Docker image on macOS or Windows")

func Detect() (Limits, error)                   { return Limits{}, errPlatform }
func CPUTime() (time.Duration, error)           { return 0, errPlatform }
func RSS() (int64, error)                       { return 0, errPlatform }
func DiskAvailable(path string) (uint64, error) { return 0, errPlatform }
