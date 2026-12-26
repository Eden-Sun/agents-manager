package appstate

import (
	"context"
	"sync"
)

type KeyedMutex[K comparable] struct {
	mu      sync.Mutex
	entries map[K]*keyedEntry
}

type keyedEntry struct {
	mu  *Mutex
	ref int
}

func NewKeyedMutex[K comparable]() *KeyedMutex[K] {
	return &KeyedMutex[K]{entries: map[K]*keyedEntry{}}
}

func (k *KeyedMutex[K]) acquire(key K) *keyedEntry {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.entries == nil {
		k.entries = map[K]*keyedEntry{}
	}
	e := k.entries[key]
	if e == nil {
		e = &keyedEntry{mu: NewMutex()}
		k.entries[key] = e
	}
	e.ref++
	return e
}

func (k *KeyedMutex[K]) drop(key K, e *keyedEntry) {
	k.mu.Lock()
	e.ref--
	if e.ref == 0 && k.entries[key] == e {
		delete(k.entries, key)
	}
	k.mu.Unlock()
}

func (k *KeyedMutex[K]) Lock(key K) func() {
	e := k.acquire(key)
	_ = e.mu.Lock(context.Background())
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Unlock()
			k.drop(key, e)
		})
	}
}

func (k *KeyedMutex[K]) LockContext(ctx context.Context, key K) (func(), error) {
	e := k.acquire(key)
	if err := e.mu.Lock(ctx); err != nil {
		k.drop(key, e)
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			e.mu.Unlock()
			k.drop(key, e)
		})
	}, nil
}

func (k *KeyedMutex[K]) Len() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.entries)
}
