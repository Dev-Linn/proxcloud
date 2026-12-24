package registryfront

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// walkEvery is how often the volume is measured, and so how old the usage of the page and the bill can be.
	walkEvery = 5 * time.Minute

	// A file costs an inode, also an empty one, and the volume has one inode for each 16 KiB (ext4). The quota counts
	// each file and directory with that much on top of its bytes, or a project could use up the volume with empty
	// uploads. The page and the bill do not count it.
	entryBytes = 16 << 10

	// Below openFree of the volume nobody begins a push (one that runs may go on, see pushFor), below runFree running ones
	// are cut: the clean-up needs room.
	openFree = 0.10
	runFree  = 0.05

	// pushFor is how long a push may finish after it last opened an upload with openFree of the volume free: then Zot's
	// clean-up takes the layers that no image names.
	pushFor = time.Hour
)

// makes is what a write that can make a repository costs until the next walk counts what it made. Zot makes the whole
// repository for an opened upload and for a manifest, also for one that it then refuses: a directory for each part of the
// name, two below it, two files, the directory of the digest's algorithm, and the upload or the manifest itself.
func makes(repository string) int64 {
	return int64(strings.Count(repository, "/")+1+6) * entryBytes
}

// usage is a project on the volume, as a walk found it.
type usage struct {
	bytes   int64
	entries int64
}

// write is a request of a customer that stores something, while it runs.
type write struct {
	opens string // the repository, when the write opens an upload that begins a push or goes on with it
	file  string // the file of the upload it adds to; "" for the others, which are on the volume once Zot has answered
	size  int64  // of that file when the write began

	charged int64 // counted against the quota
	left    int64 // the part of it that has not arrived yet; 0 when the length is not known

	// The part of charged that a walk finds in the file: the last finished walk, and the last one that was started.
	seen, next int64
}

// onDisk is the part of charged that is in files a walk from now on finds. Zot writes an upload as it arrives, but it may
// be behind, for as long as it likes.
func (w *write) onDisk() int64 {
	if w.file == "" {
		return 0
	}
	info, err := os.Lstat(w.file)
	if errors.Is(err, fs.ErrNotExist) {
		return w.charged // it is a layer by now, or gone
	}
	if err != nil {
		return 0
	}
	return min(max(info.Size()-w.size, 0), w.charged)
}

type project struct {
	stored  usage // the last finished walk
	running map[*write]struct{}
	// What the writes that have ended brought beside what a walk found of them: since the last finished walk began, and
	// since the last one that was started began. A walk may find it too, so the sum never says too little; it can say
	// too much until the next walk, which is right for a limit and wrong for an invoice.
	ended, during int64
	// The bytes of writes that ended without an answer of Zot, which may still be writing them. The walk that begins next
	// may miss them, so they count for one more. carried is the part that the last started walk is that one for.
	late, carried int64
	pushes        map[string]time.Time // repository -> when a push last opened an upload in it (write.opens)
	places        chan struct{}        // one for each write that may run at once
}

// ledger knows what each project has on the volume. The volume has one directory per project (the first part of a
// repository's name is the project's id).
type ledger struct {
	root    string
	uploads int
	space   func() (size, free int64, share float64)
	log     *slog.Logger

	measured chan struct{} // closed when the first walk has ended

	mu       sync.Mutex
	at       time.Time // when the last finished walk began
	projects map[string]*project
}

func newLedger(root string, uploads int, log *slog.Logger) *ledger {
	return &ledger{root: root, uploads: uploads, log: log, space: func() (int64, int64, float64) { return volumeSpace(root) },
		measured: make(chan struct{}), projects: map[string]*project{}}
}

// of is the project's account. The caller holds mu.
func (l *ledger) of(id string) *project {
	p := l.projects[id]
	if p == nil {
		p = &project{running: map[*write]struct{}{}, pushes: map[string]time.Time{}, places: make(chan struct{}, l.uploads)}
		l.projects[id] = p
	}
	return p
}

// run measures the volume until ctx ends.
func (l *ledger) run(ctx context.Context) {
	for {
		wait := walkEvery
		if err := l.walk(); err != nil {
			l.log.Error("registry-front: measuring the volume failed, the last numbers stay", "err", err)
			wait = 10 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// walk measures every project. One that fails changes nothing.
// ponytail: it looks at every file of the volume each time; keep a count per directory if walks ever take minutes.
func (l *ledger) walk() error {
	began := l.start()
	found, err := measure(l.root)
	if err == nil {
		l.finish(began, found)
	}
	return err
}

// start notes, before a walk looks at the first file, what of the running writes it can find.
func (l *ledger) start() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.projects {
		p.during, p.carried = 0, p.late
		for w := range p.running {
			w.next = w.onDisk()
		}
	}
	return time.Now()
}

// finish takes over what the walk that start began has found.
func (l *ledger) finish(began time.Time, found map[string]usage) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id := range found {
		l.of(id)
	}
	for id, p := range l.projects {
		p.stored = found[id] // a project without a directory has nothing
		p.ended = p.during + p.carried
		p.late -= p.carried
		p.carried = 0
		for w := range p.running {
			w.seen = w.next
		}
		maps.DeleteFunc(p.pushes, func(_ string, at time.Time) bool { return time.Since(at) > pushFor })
	}
	if l.at.IsZero() {
		close(l.measured)
	}
	l.at = began
}

// projectDirRe is a first part of a repository's name. The file system's own lost+found is none, and nobody may read it.
var projectDirRe = regexp.MustCompile(`^` + namePart + `$`)

// measure adds up the files of each project, one with several names once (by its inode). Zot renames a finished upload
// from .uploads to blobs, and a directory is read in the order of its names: the walk meets such a file twice at worst,
// never not at all.
func measure(root string) (map[string]usage, error) {
	dirs, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	out := map[string]usage{}
	for _, dir := range dirs {
		if !dir.IsDir() || !projectDirRe.MatchString(dir.Name()) {
			continue
		}
		var u usage
		seen := map[uint64]bool{}
		err := filepath.WalkDir(filepath.Join(root, dir.Name()), func(_ string, d fs.DirEntry, err error) error {
			var info fs.FileInfo
			if err == nil {
				info, err = d.Info()
			}
			if errors.Is(err, fs.ErrNotExist) {
				return nil // finished, deleted or cleaned up since its directory was read
			}
			if err != nil {
				return err
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				if seen[st.Ino] {
					return nil
				}
				seen[st.Ino] = true
			}
			u.entries++
			if info.Mode().IsRegular() {
				u.bytes += info.Size()
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		out[dir.Name()] = u
	}
	return out, nil
}

// volumeSpace is the size of the volume, what is free of it for a process that is not root, and the free share: of the
// bytes or of the inodes, whichever is less. A volume that cannot be asked has nothing free.
func volumeSpace(root string) (size, free int64, share float64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(root, &st); err != nil || st.Blocks == 0 {
		return 0, 0, 0
	}
	usable := st.Blocks - st.Bfree + st.Bavail
	share = float64(st.Bavail) / float64(max(usable, 1))
	if st.Files > 0 { // btrfs counts none
		share = min(share, float64(st.Ffree)/float64(st.Files))
	}
	return int64(usable) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize), share
}

// admitted is what counts against the quota. The caller holds mu.
func (p *project) admitted() int64 {
	n := p.stored.bytes + p.stored.entries*entryBytes + p.ended
	for w := range p.running {
		n += max(w.charged-w.seen, 0)
	}
	return n
}

var (
	errFull = errors.New("the quota has no room for it")
	errBusy = errors.New("another request writes to the same upload")
	errGone = errors.New("there is no such upload")
)

// begin charges what a write is known to bring and counts it as running until end, or refuses it and changes nothing.
// used is what counts against the quota.
func (l *ledger) begin(id string, w *write, quota int64) (used int64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := l.of(id)
	if used = p.admitted(); w.charged > quota-used {
		return used, errFull
	}
	if w.file != "" {
		for other := range p.running {
			if other.file == w.file { // whose bytes the file has could not be told; no client does it
				return used, errBusy
			}
		}
		// Zot makes the file before it answers the opening. For an upload it does not know it makes the whole repository
		// first and says so then, so such a write must not reach it.
		info, err := os.Lstat(w.file)
		if err != nil {
			return used, errGone
		}
		w.size = info.Size()
	}
	if w.opens != "" {
		p.pushes[w.opens] = time.Now()
	}
	p.running[w] = struct{}{}
	return used, nil
}

// take counts n bytes of a write that have arrived, or refuses them and counts nothing.
func (l *ledger) take(id string, w *write, n, quota int64) (used int64, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if w.left > 0 { // charged at its beginning
		w.left -= min(n, w.left)
		return 0, true
	}
	if used = l.of(id).admitted(); n > quota-used {
		return used, false
	}
	w.charged += n
	return used + n, true
}

// end is the end of a write. What did not arrive is given back. answered is whether Zot said how it ended: if so, all it
// stored is on the volume.
func (l *ledger) end(id string, w *write, answered bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := l.of(id)
	delete(p.running, w)
	w.charged -= w.left
	w.left = 0
	p.ended += max(w.charged-w.seen, 0)
	p.during += max(w.charged-w.next, 0)
	if !answered {
		p.late += w.charged - w.onDisk()
	}
}

// pushing reports that a push to the repository is under way: it opened an upload within the last hour, when the volume
// had room for new ones.
func (l *ledger) pushing(id, repository string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	at, ok := l.of(id).pushes[repository]
	return ok && time.Since(at) <= pushFor
}

// place waits until fewer writes of the project run than may. free gives the place back.
func (l *ledger) place(ctx context.Context, id string) (free func(), err error) {
	l.mu.Lock()
	places := l.of(id).places
	l.mu.Unlock()
	select {
	case places <- struct{}{}:
		return func() { <-places }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Usage is the answer of /usage. Projects has the bytes of each project's files at the last walk, for the page and the
// bill; a project that is not there has none. The quota counts more: 16 KiB for each file and directory, and what came in
// since. So a push can be refused while this number is still below the quota; the refusal names the one that counts.
type Usage struct {
	MeasuredAt time.Time        `json:"measuredAt"`
	Projects   map[string]int64 `json:"projects"`
	Volume     struct {
		SizeBytes int64 `json:"sizeBytes"`
		FreeBytes int64 `json:"freeBytes"`
		// FreeShare is what stops pushes when it is low (openFree, runFree), 0 to 1: of the bytes or of the inodes,
		// whichever has less left.
		FreeShare float64 `json:"freeShare"`
	} `json:"volume"`
}

// usage is what the last finished walk found. ok is false before the first one has ended.
func (l *ledger) usage() (u Usage, ok bool) {
	u.Volume.SizeBytes, u.Volume.FreeBytes, u.Volume.FreeShare = l.space()
	l.mu.Lock()
	defer l.mu.Unlock()
	u.MeasuredAt, u.Projects = l.at.UTC(), map[string]int64{}
	for id, p := range l.projects {
		if p.stored.entries > 0 {
			u.Projects[id] = p.stored.bytes
		}
	}
	return u, !l.at.IsZero()
}
