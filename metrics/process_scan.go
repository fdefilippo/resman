package metrics

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/fdefilippo/resman/config"
	"github.com/fdefilippo/resman/internal/processactivity"
	"github.com/fdefilippo/resman/internal/processidentity"
)

const maxProcessScanWorkers = 4

// processScanSample contains fresh I/O only. Workers never mutate a sampling stream.
type processScanSample struct {
	pid          int32
	uid          int
	valid        bool
	identity     processidentity.Identity
	identityErr  error
	stat         processactivity.ProcStat
	sampledAt    time.Time
	memoryBytes  uint64
	memorySource processactivity.MemorySource
	memoryErr    error
	io           processIOCounters
	ioErr        error
	err          error
}

func (c *Collector) processWorkerCount() int {
	count := min(maxProcessScanWorkers, runtime.GOMAXPROCS(0))
	if c.processScanWorkers > 0 {
		count = min(maxProcessScanWorkers, c.processScanWorkers)
	}
	return max(1, count)
}

// readProcessSamples bounds simultaneous kernel work and joins every worker
// before the owner consumes results in the original enumeration order.
func (c *Collector) readProcessSamples(pids []int32, cfg *config.Config) []processScanSample {
	results := make([]processScanSample, len(pids))
	count := min(len(pids), c.processWorkerCount())
	if count == 0 {
		return results
	}
	if count == 1 {
		for i, pid := range pids {
			results[i] = c.readProcessSample(pid, cfg)
		}
		return results
	}
	jobs := make(chan int)
	var workers sync.WaitGroup
	workers.Add(count)
	for range count {
		go func() {
			defer workers.Done()
			for i := range jobs {
				results[i] = c.readProcessSample(pids[i], cfg)
			}
		}()
	}
	for i := range pids {
		jobs <- i
	}
	close(jobs)
	workers.Wait()
	return results
}

func (c *Collector) readProcessSample(pid int32, cfg *config.Config) processScanSample {
	sample := processScanSample{pid: pid}
	root := c.procRoot()
	// Bracket UID and executable too: a recycled PID must not mix old metadata
	// with a new lifetime. Unmonitored PIDs need only this initial stat read.
	var statErr error
	sample.stat, statErr = c.readProcessStat(root, int(pid), c.processClockTicks)
	sample.sampledAt = c.currentTime()
	uid, err := c.getUIDFromStatusFile(filepath.Join(root, strconv.Itoa(int(pid)), "status"))
	if err != nil {
		if !processidentity.Vanished(err) {
			sample.err = fmt.Errorf("read process UID: %w", err)
		}
		return sample
	}
	sample.uid = uid
	if uid < cfg.GetSystemUIDMin() || uid > cfg.GetSystemUIDMax() || uid > config.MaxValidUID {
		return sample
	}
	if statErr != nil {
		if !processidentity.Vanished(statErr) {
			sample.err = fmt.Errorf("read authoritative process stat: %w", statErr)
		}
		return sample
	}
	sample.identity, sample.identityErr = processidentity.Read(root, int(pid))
	// A dead group leader loses exe and its address space while the group's
	// CPU and I/O counters can still advance. Only the guard decides exit.
	rssAvailable := sample.stat.State != 'Z'
	sample.memoryBytes, sample.memorySource = c.getProcessMemorySample(int(pid), sample.stat.RSSBytes, rssAvailable)
	if sample.memorySource == processactivity.MemoryUnknown {
		sample.memoryBytes, sample.memorySource, sample.memoryErr = c.liveThreadMemory(int(pid))
	}
	sample.io, sample.ioErr = c.getProcessIO(int(pid))
	guard, err := c.readProcessStat(root, int(pid), c.processClockTicks)
	if err != nil {
		if !processidentity.Vanished(err) {
			sample.err = fmt.Errorf("guard authoritative process stat: %w", err)
		}
		return sample
	}
	if guard.StartTicks != sample.stat.StartTicks {
		sample.err = fmt.Errorf("process lifetime changed during authoritative sample")
		return sample
	}
	if guard.State == 'Z' && guard.Threads <= 1 {
		return sample
	}
	sample.valid = true
	return sample
}

// liveThreadMemory samples the shared address space once. Resolve every TID
// through the group's task directory, inside the two process lifetime reads.
func (c *Collector) liveThreadMemory(pid int) (uint64, processactivity.MemorySource, error) {
	root := filepath.Join(c.procRoot(), strconv.Itoa(pid), "task")
	tasks, err := os.Open(root)
	if err != nil {
		return 0, processactivity.MemoryUnknown, fmt.Errorf("open thread directory: %w", err)
	}
	defer func() { _ = tasks.Close() }()
	for {
		names, readErr := tasks.Readdirnames(64)
		for _, name := range names {
			tid, err := strconv.Atoi(name)
			if err != nil || tid <= 0 || tid == pid {
				continue
			}
			stat, err := processactivity.ReadStat(root, tid, c.processClockTicks)
			if err != nil || stat.State == 'Z' {
				continue
			}
			// A thread exiting during the scan may have lost its mm too.
			size, source := readProcessMemory(root, tid, stat.RSSBytes, stat.RSSBytes > 0)
			if source != processactivity.MemoryUnknown {
				return size, source, nil
			}
		}
		if readErr == io.EOF {
			return 0, processactivity.MemoryUnknown, fmt.Errorf("no readable address space for live thread group")
		}
		if readErr != nil {
			return 0, processactivity.MemoryUnknown, fmt.Errorf("enumerate threads: %w", readErr)
		}
	}
}
