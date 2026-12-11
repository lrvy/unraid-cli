package adapters

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

type linuxShareQueueLease struct {
	mu       sync.Mutex
	f        *os.File
	broken   bool
	released bool
	events   chan os.Signal
	stop     chan struct{}
	done     chan struct{}
}

func queueFcntl(f *os.File, cmd, arg int) (uintptr, error) {
	v, _, e := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), uintptr(cmd), uintptr(arg))
	if e != 0 {
		return 0, e
	}
	return v, nil
}

func acquireShareQueueLease(f *os.File) (shareQueueLease, error) {
	l := &linuxShareQueueLease{f: f, events: make(chan os.Signal, 1), stop: make(chan struct{}), done: make(chan struct{})}
	// The native WebGUI never takes an advisory flock. A kernel file lease
	// fails when other descriptors are open and notifies us on new opens.
	signal.Notify(l.events, syscall.SIGIO)
	if _, err := queueFcntl(f, syscall.F_SETLEASE, syscall.F_WRLCK); err != nil {
		signal.Stop(l.events)
		return nil, err
	}
	go func() {
		defer close(l.done)
		select {
		case <-l.events:
			l.mu.Lock()
			l.broken = true
			l.release()
			l.mu.Unlock()
		case <-l.stop:
		}
	}()
	return l, nil
}

func (l *linuxShareQueueLease) release() {
	if !l.released {
		_, _ = queueFcntl(l.f, syscall.F_SETLEASE, syscall.F_UNLCK)
		l.released = true
	}
}

func (l *linuxShareQueueLease) commit(change func() error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer l.release()
	mode, err := queueFcntl(l.f, syscall.F_GETLEASE, 0)
	if l.broken || l.released || err != nil || mode != syscall.F_WRLCK {
		return errors.Join(ErrNotApplied, errors.New("native queue writer conflict"))
	}
	// Release immediately after the single queue mutation. Never keep a
	// native client waiting through fsync or receipt/readback processing.
	return change()
}

func (l *linuxShareQueueLease) close() {
	l.mu.Lock()
	l.release()
	l.mu.Unlock()
	signal.Stop(l.events)
	close(l.stop)
	<-l.done
}

// On Linux tmpfs, a pipe-to-file splice takes an ITER_BVEC through
// iter_file_splice_write and generic_perform_write. For a single destination
// page, the kernel copies the already-present pipe bytes with memcpy and calls
// shmem_write_end once. A process exit cannot interrupt that kernel memcpy.
// Ordinary pwrite with a user buffer can fault and leave a short JSON row.
func canMaskQueueRow(f *os.File, s queueUndoSpan) error {
	if !s.insidePage() {
		return errors.New("native queue row spans multiple pages")
	}
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(int(f.Fd()), &fs); err != nil {
		return err
	}
	const tmpfsMagic = 0x01021994
	if fs.Type != tmpfsMagic {
		return errors.New("middle queue removal requires tmpfs")
	}
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		return err
	}
	if uint64(s.end) > limit.Cur {
		return errors.New("queue row exceeds the process file-size limit")
	}
	return nil
}

func maskQueueRow(f, pipe *os.File, s queueUndoSpan) error {
	offset := int64(s.start)
	size := s.end - s.start
	n, err := syscall.Splice(int(pipe.Fd()), nil, int(f.Fd()), &offset, size, 0)
	if err != nil {
		return err
	}
	if int(n) != size {
		return io.ErrShortWrite
	}
	return nil
}
