//go:build windows

package bot

func diskUsage(path string) (used, total string) {
	return "N/A", "N/A"
}
