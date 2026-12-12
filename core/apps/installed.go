package apps

import (
	"kyrux/core/settings"

	_ "kyrux/apps/initial"
)

func init() {
	settings.InstalledApps = []string{
		"initial",
	}
}
