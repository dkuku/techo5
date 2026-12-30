//go:build !panel && !(dot && cone)

package diag

// coresHere: an Echo's daemon may hold cores online through MediaTek's hotplug governor.
const coresHere = true
