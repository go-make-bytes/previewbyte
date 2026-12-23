// Package sheet reads an Excel workbook (.xlsx, .xlsm) sent by a stranger into
// text: its sheets, and a window of rows of one of them, each cell with what a
// person sees, the stored value and the formula. Nothing is computed, fetched or
// run, nothing is written to disk, and no error carries anything of the file.
//
// The cell data is streamed out of the archive; the workbook is never loaded as a
// whole object tree, whose size the file itself would decide. Every cost the file
// could raise is bounded before it is paid: the number of archive parts, the bytes
// really unpacked, the length of one XML tag or text run, the nesting, the number
// format table, the time and the number of readings at once.
package sheet

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// What a reading can end in, besides an answer. None of them carries anything of
// the file.
var (
	// ErrUnsupportedFormat means the bytes are not an .xlsx or .xlsm workbook.
	ErrUnsupportedFormat = errors.New("unsupported_format")
	// ErrEncrypted means the workbook is protected with a password to open.
	ErrEncrypted = errors.New("encrypted")
	// ErrCorrupt means the file claims to be a workbook and cannot be read as one.
	ErrCorrupt = errors.New("corrupt")
	// ErrTooLarge means reading the file would pass one of the bounds: size, parts
	// or time.
	ErrTooLarge = errors.New("too_large")
	// ErrBusy means every reading slot was taken for the whole wait.
	ErrBusy = errors.New("busy")
	// ErrPanic is an ErrCorrupt that came from a panic while reading.
	ErrPanic = errors.Join(ErrCorrupt, errors.New("the reader panicked"))
)

const (
	// maxParts is the most entries the archive may have.
	maxParts = 10_000
	// maxSheets is the most sheets a workbook may list.
	maxSheets = 2_000
	// maxCellRunes is where a cell's text, value or formula is cut.
	maxCellRunes = 1_000
)

// Config bounds the readings.
type Config struct {
	// MaxUnpackedBytes is the most the archive's parts may unpack to.
	MaxUnpackedBytes int64
	// Slots is how many workbooks are read at once.
	Slots int
	// Wait bounds the wait for a slot.
	Wait time.Duration
	// Timeout bounds one reading.
	Timeout time.Duration
	// StuckAfter is when a reading still running is taken to be stuck; zero is
	// Timeout and 30 seconds more.
	StuckAfter time.Duration
	// OnStuck is told of a stuck reading, once for each. It gets nothing of the
	// file.
	OnStuck func()
}

// Query picks what to read. The caller validates the ranges.
type Query struct {
	Sheet    int // one-based number of the sheet
	From     int // one-based number of the first row asked for
	Count    int // most rows with something in them
	MaxBytes int // most bytes the encoded answer may have
}

// Reader reads workbooks, a bounded number at once.
type Reader struct {
	cfg   Config
	slots chan struct{}
	// stuck counts the readings running long past their time.
	stuck atomic.Int32
	// testHook runs inside a reading, for the test of a panic.
	testHook func()
}

// NewReader builds a reader.
func NewReader(cfg Config) *Reader {
	if cfg.StuckAfter <= 0 {
		cfg.StuckAfter = cfg.Timeout + 30*time.Second
	}

	return &Reader{cfg: cfg, slots: make(chan struct{}, max(cfg.Slots, 1))}
}

// Acquire takes a reading slot, waiting at most the configured time, and returns
// the function that gives it back. It is taken before the file is received, so that
// no more files are held in memory than are being read.
func (r *Reader) Acquire() (func(), error) {
	release := func() { <-r.slots }

	select {
	case r.slots <- struct{}{}:
		return release, nil
	default:
	}

	timer := time.NewTimer(r.cfg.Wait)
	defer timer.Stop()

	select {
	case r.slots <- struct{}{}:
		return release, nil
	case <-timer.C:
		return nil, ErrBusy
	}
}

// Stuck reports that a reading has been running long past its time. It stops by
// itself at its time unless something in it does not come back; only a restart of
// the process ends such a one, so the service says it is not ready.
func (r *Reader) Stuck() bool { return r.stuck.Load() > 0 }

// watch counts the reading as stuck if it is still running after StuckAfter, and
// returns what to call when it has ended.
func (r *Reader) watch() func() {
	var mu sync.Mutex
	ended, counted := false, false
	timer := time.AfterFunc(r.cfg.StuckAfter, func() {
		mu.Lock()
		defer mu.Unlock()
		if ended {
			return
		}
		counted = true
		r.stuck.Add(1)
		if r.cfg.OnStuck != nil {
			r.cfg.OnStuck()
		}
	})

	return func() {
		timer.Stop()
		mu.Lock()
		defer mu.Unlock()
		ended = true
		if counted {
			r.stuck.Add(-1)
		}
	}
}

// Read answers the query over the workbook in data as the encoded JSON answer. The
// caller holds a slot. It stops by itself once the timeout has passed (ErrTooLarge),
// so it never outlives its slot, and a panic while reading is ErrPanic.
func (r *Reader) Read(data []byte, q Query) (out []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			// The panic value may quote the file: it is dropped.
			out, err = nil, ErrPanic
		}
	}()

	defer r.watch()()

	if r.testHook != nil {
		r.testHook()
	}

	a, err := openArchive(data, r.cfg.MaxUnpackedBytes, time.Now().Add(r.cfg.Timeout))
	if err != nil {
		return nil, err
	}

	return a.read(q)
}
