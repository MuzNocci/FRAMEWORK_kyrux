package apps

import (
	"kyrux/core/settings"

	_ "kyrux/apps/test"
)

func init() {
	settings.InstalledApps = []string{
		"test",
	}
}
