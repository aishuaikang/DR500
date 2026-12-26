package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"
)

type storedOperation struct {
	Key       string          `json:"key"`
	Hash      string          `json:"hash"`
	ClientID  string          `json:"clientId"`
	RequestID string          `json:"requestId"`
	Method    string          `json:"method"`
	RunID     string          `json:"runId"`
	UpdatedAt time.Time       `json:"updatedAt"`
	Reply     json.RawMessage `json:"reply"`
}

type interfaceJournal struct {
	Version    int                        `json:"version"`
	Run        *ControlRun                `json:"run"`
	Operations map[string]storedOperation `json:"operations"`
}

type interfaceStore struct {
	// Commits are serialized through fsync and rename so later writes cannot
	// replace a newer task with an older snapshot.
	mu          sync.Mutex
	path        string
	data        interfaceJournal
	beforeWrite func()
}

func newInterfaceStore(path string) (*interfaceStore, error) {
	store := &interfaceStore{
		path: path,
		data: interfaceJournal{Version: 1, Operations: map[string]storedOperation{}},
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &store.data); err != nil {
		return nil, fmt.Errorf("任务记录无法解析，已禁止新启动：%w", err)
	}
	if store.data.Version != 1 {
		return nil, errors.New("任务记录版本不受支持，已禁止新启动")
	}
	if store.data.Operations == nil {
		store.data.Operations = map[string]storedOperation{}
	}
	return store, nil
}

func (store *interfaceStore) snapshot() interfaceJournal {
	store.mu.Lock()
	defer store.mu.Unlock()
	return cloneInterfaceJournal(store.data)
}

func cloneInterfaceJournal(value interfaceJournal) interfaceJournal {
	result := interfaceJournal{Version: value.Version, Operations: map[string]storedOperation{}}
	if value.Run != nil {
		run := *value.Run
		result.Run = &run
	}
	for key, operation := range value.Operations {
		operation.Reply = append(json.RawMessage{}, operation.Reply...)
		result.Operations[key] = operation
	}
	return result
}

func (store *interfaceStore) commit(update func(*interfaceJournal)) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	next := cloneInterfaceJournal(store.data)
	update(&next)
	pruneInterfaceOperations(&next)
	if store.beforeWrite != nil {
		store.beforeWrite()
	}
	if err := writeInterfaceJSON(store.path, next); err != nil {
		return err
	}
	store.data = next
	return nil
}

func pruneInterfaceOperations(journal *interfaceJournal) {
	if len(journal.Operations) <= 4096 {
		return
	}
	keys := make([]string, 0, len(journal.Operations))
	for key, operation := range journal.Operations {
		var message APIMessage
		if json.Unmarshal(operation.Reply, &message) == nil && message.Type != "accepted" {
			keys = append(keys, key)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		return journal.Operations[keys[i]].UpdatedAt.Before(journal.Operations[keys[j]].UpdatedAt)
	})
	for _, key := range keys {
		if len(journal.Operations) <= 4096 {
			break
		}
		delete(journal.Operations, key)
	}
}
