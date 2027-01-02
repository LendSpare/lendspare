package app

// A Microsoft Store LendSpare starts with Windows through its package's StartupTask. These are
// the states the settings page knows; "" is a LendSpare that is not packaged, or no answer.
const (
	startupOn      = "on"
	startupOff     = "off"
	startupBlocked = "blocked" // switched off in Windows' own list: only the person can switch it on there
	startupPolicy  = "policy"  // decided by the organisation that manages this computer
)

// startupName translates Windows.ApplicationModel.StartupTaskState.
func startupName(state uint32) string {
	switch state {
	case 0:
		return startupOff
	case 1:
		return startupBlocked
	case 2:
		return startupOn
	case 3, 4:
		return startupPolicy
	}
	return ""
}
