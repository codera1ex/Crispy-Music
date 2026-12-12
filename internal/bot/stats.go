/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/mem"
	"github.com/shirou/gopsutil/v3/process"
)

type AppStats struct {
	Uptime     string
	Goroutines int
	GoVersion  string

	AppMemUsed string
	AppHeap    string
	GCCount    uint32
	GCPause    string

	MemLimit  string
	DiskUsed  string
	DiskTotal string

	SystemCPU string
	AppCPU    string

	SystemMemUsed  string
	SystemMemTotal string
	CPUCores       int
}

func humanBytes(bytes uint64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %ciB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

func readContainerMemLimit() uint64 {
	if data, err := os.ReadFile("/sys/fs/cgroup/memory.max"); err == nil {
		val := strings.TrimSpace(string(data))
		if val != "max" {
			if v, err := strconv.ParseUint(val, 10, 64); err == nil {
				return v
			}
		}
	}

	if data, err := os.ReadFile("/sys/fs/cgroup/memory/memory.limit_in_bytes"); err == nil {
		if v, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err == nil && v < (1<<60) {
			return v
		}
	}
	return 0
}

func diskUsage(path string) (used, total string) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return "N/A", "N/A"
	}

	totalBytes := stat.Blocks * uint64(stat.Bsize)
	freeBytes := stat.Bfree * uint64(stat.Bsize)
	usedBytes := totalBytes - freeBytes

	return humanBytes(usedBytes), humanBytes(totalBytes)
}

func systemMemoryStats() (used, total string) {
	v, err := mem.VirtualMemory()
	if err != nil {
		return "N/A", "N/A"
	}
	return humanBytes(v.Used), humanBytes(v.Total)
}

func appMemoryStats() (used, heap string, gc uint32, pause string) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	return humanBytes(ms.Alloc),
		humanBytes(ms.HeapAlloc),
		ms.NumGC,
		(time.Duration(ms.PauseTotalNs) * time.Nanosecond).String()
}

func systemCPUPercent() string {
	p, err := cpu.Percent(500*time.Millisecond, false)
	if err != nil || len(p) == 0 {
		return "N/A"
	}
	return fmt.Sprintf("%.2f%%", p[0])
}

func appCPUPercent() string {
	p, err := process.NewProcess(int32(os.Getpid()))
	if err != nil {
		return "N/A"
	}

	v, err := p.CPUPercent()
	if err != nil {
		return "N/A"
	}

	return fmt.Sprintf("%.2f%%", v)
}

func gatherAppStats() *AppStats {
	memUsed, heap, gcCount, gcPause := appMemoryStats()
	sysMemUsed, sysMemTotal := systemMemoryStats()

	root := "/"
	if runtime.GOOS == "windows" {
		root = "C:\\"
	}

	dUsed, dTotal := diskUsage(root)

	for _, p := range []string{"./data", "./downloads", "/app/data", root} {
		if _, err := os.Stat(p); err == nil {
			dUsed, dTotal = diskUsage(p)
			break
		}
	}

	stats := &AppStats{
		Uptime:     time.Since(startTime).Round(time.Second).String(),
		Goroutines: runtime.NumGoroutine(),
		GoVersion:  runtime.Version(),

		AppMemUsed: memUsed,
		AppHeap:    heap,
		GCCount:    gcCount,
		GCPause:    gcPause,

		DiskUsed:  dUsed,
		DiskTotal: dTotal,

		SystemCPU:      systemCPUPercent(),
		AppCPU:         appCPUPercent(),
		SystemMemUsed:  sysMemUsed,
		SystemMemTotal: sysMemTotal,
		CPUCores:       runtime.NumCPU(),
	}

	if limit := readContainerMemLimit(); limit > 0 {
		stats.MemLimit = humanBytes(limit)
		stats.SystemMemTotal = stats.MemLimit
	}

	return stats
}
func statsHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)

	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	sysMsg, err := c.SendMessage(m.ChatId, "⏳ <b>ᴄᴏʟʟᴇᴄᴛɪɴɢ ʀᴜɴᴛɪᴍᴇ ᴍᴇᴛʀɪᴄs…</b>", &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
	if err != nil {
		return err
	}

	text := buildSystemStatsHTML(c)
	_, _ = c.EditMessageText(m.ChatId, sysMsg.Id, text, &td.EditMessageTextOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           sudoPanelBackKeyboard(),
	})
	return nil
}
