package app

import "github.com/fdefilippo/resman/internal/sdnotify"

const systemdReadyState = "READY=1\nSTATUS=ResMan is ready"

// notifySystemdReady reports that bootstrap completed to a Type=notify service
// manager.
func notifySystemdReady() error { return sdnotify.Notify(systemdReadyState) }
