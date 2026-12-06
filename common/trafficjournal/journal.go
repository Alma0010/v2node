package trafficjournal

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

const readySuffix = ".ready.json"
const reliableSuffix = ".reliable.json"
const uncertainSuffix = ".unconfirmed.json"

var batchIDPattern = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")

type Batch struct {
	Version  int
	ID       string
	Body     []byte
	BodyHash string
	Created  int64
	path     string
	Reliable bool
}

type Journal struct {
	dir  string
	lock *flock.Flock
}

func Open(base, panel string, nodeID int) (*Journal, error) {
	if base == "" || panel == "" || nodeID <= 0 {
		return nil, errors.New("traffic journal requires a directory, panel, and node ID")
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("%s\n%d", strings.TrimRight(panel, "/"), nodeID)))
	dir := filepath.Join(base, hex.EncodeToString(key[:]))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create traffic journal: %w", err)
	}
	lock := flock.New(filepath.Join(dir, "writer.lock"), flock.SetPermissions(0600))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("lock traffic journal: %w", err)
	}
	if !ok {
		return nil, errors.New("traffic journal is already in use")
	}
	return &Journal{dir: dir, lock: lock}, nil
}

func (j *Journal) Dir() string { return j.dir }

func (j *Journal) Close() error { return j.lock.Unlock() }

// Store persists the batch before its counters are acknowledged.
func (j *Journal) Store(body []byte) (string, error) {
	if len(body) == 0 || len(body) > 8*1024*1024 || !json.Valid(body) {
		return "", errors.New("invalid traffic batch body")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	uuid := fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
	digest := sha256.Sum256(body)
	batch := Batch{Version: 1, ID: uuid, Body: body, BodyHash: hex.EncodeToString(digest[:]), Created: time.Now().Unix()}
	data, err := json.Marshal(batch)
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("%020d-%s%s", time.Now().UnixNano(), uuid, readySuffix)
	path := filepath.Join(j.dir, name)
	f, err := os.CreateTemp(j.dir, ".traffic-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create traffic batch: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", fmt.Errorf("write traffic batch: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return "", fmt.Errorf("sync traffic batch: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if _, err := os.Lstat(path); err == nil {
		return "", errors.New("traffic batch already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", fmt.Errorf("publish traffic batch: %w", err)
	}
	if err := syncDir(j.dir); err != nil {
		// The batch is visible. Keep it and acknowledge these counters so the
		// running process cannot publish the same traffic twice.
		return uuid, fmt.Errorf("%w: sync journal directory: %v", ErrVisible, err)
	}
	return uuid, nil
}

var ErrVisible = errors.New("traffic batch is visible but directory sync failed")

func (j *Journal) Next() (*Batch, error) {
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, f := range files {
		if strings.HasSuffix(f.Name(), readySuffix) || strings.HasSuffix(f.Name(), reliableSuffix) {
			if !f.Type().IsRegular() {
				return nil, errors.New("invalid traffic journal entry")
			}
			names = append(names, f.Name())
		}
	}
	if len(names) == 0 {
		return nil, nil
	}
	sort.Strings(names)
	path := filepath.Join(j.dir, names[0])
	return j.load(path)
}

func (j *Journal) load(path string) (*Batch, error) {
	name := filepath.Base(path)
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.Size() > 12*1024*1024 {
		return nil, fmt.Errorf("saved traffic batch is too large: %s", name)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var batch Batch
	if err := json.Unmarshal(data, &batch); err != nil || batch.Version != 1 || !batchIDPattern.MatchString(batch.ID) || len(batch.Body) == 0 || !json.Valid(batch.Body) {
		return nil, fmt.Errorf("invalid saved traffic batch %s", name)
	}
	digest := sha256.Sum256(batch.Body)
	if batch.BodyHash != hex.EncodeToString(digest[:]) || !strings.Contains(name, "-"+batch.ID+".") {
		return nil, fmt.Errorf("saved traffic batch failed integrity check: %s", name)
	}
	batch.path = path
	batch.Reliable = strings.HasSuffix(path, reliableSuffix)
	return &batch, nil
}

func (j *Journal) ListUnconfirmed() ([]*Batch, error) {
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return nil, err
	}
	var batches []*Batch
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), uncertainSuffix) {
			continue
		}
		if !file.Type().IsRegular() {
			return nil, errors.New("invalid unconfirmed traffic entry")
		}
		batch, err := j.load(filepath.Join(j.dir, file.Name()))
		if err != nil {
			return nil, err
		}
		batches = append(batches, batch)
	}
	sort.Slice(batches, func(i, k int) bool { return batches[i].path < batches[k].path })
	return batches, nil
}

func (j *Journal) ResolveUnconfirmed(id string, retry bool) error {
	batches, err := j.ListUnconfirmed()
	if err != nil {
		return err
	}
	for _, batch := range batches {
		if batch.ID != id {
			continue
		}
		if !retry {
			return j.Remove(batch)
		}
		path := strings.TrimSuffix(batch.path, uncertainSuffix) + readySuffix
		if _, err := os.Lstat(path); err == nil {
			return errors.New("ready traffic batch already exists")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(batch.path, path); err != nil {
			return err
		}
		return syncDir(j.dir)
	}
	return errors.New("unconfirmed traffic batch not found")
}

// StageReliable binds an attempted batch to the idempotent endpoint permanently.
func (j *Journal) StageReliable(batch *Batch) error {
	if batch.Reliable {
		return nil
	}
	path := strings.TrimSuffix(batch.path, readySuffix) + reliableSuffix
	if err := os.Rename(batch.path, path); err != nil {
		return err
	}
	batch.path = path
	batch.Reliable = true
	return syncDir(j.dir)
}

// StageLegacy prevents automatic replay if the old panel's acknowledgement is lost.
func (j *Journal) StageLegacy(batch *Batch) error {
	if batch.Reliable {
		return errors.New("reliable traffic batch cannot be sent to a legacy endpoint")
	}
	path := strings.TrimSuffix(batch.path, readySuffix) + uncertainSuffix
	if err := os.Rename(batch.path, path); err != nil {
		return err
	}
	batch.path = path
	return syncDir(j.dir)
}

func (j *Journal) Remove(batch *Batch) error {
	if err := os.Remove(batch.path); err != nil {
		return err
	}
	return syncDir(j.dir)
}

func (j *Journal) Unconfirmed() (int, error) {
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, f := range files {
		if strings.HasSuffix(f.Name(), uncertainSuffix) {
			count++
		}
	}
	return count, nil
}
