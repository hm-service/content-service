package cache

import (
	"bytes"
	"path/filepath"
	"sync"
	"testing"
)

// The .NET ICache contract is the reference for these tests: the implementation
// may change, but the behavior of a byte key/value store must not.

func openContractStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestContractMissingKeyIsNil(t *testing.T) {
	store := openContractStore(t)
	if err := store.Put("present", []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get("absent"); err != nil || got != nil {
		t.Fatalf("Get(absent) = %#v, %v; want nil, nil", got, err)
	}
}

func TestContractRoundTripsEmptyAndArbitraryLengths(t *testing.T) {
	store := openContractStore(t)
	for _, length := range []int{0, 1, 255, 4096, 1 << 20} {
		value := make([]byte, length)
		for index := range value {
			value[index] = byte(index)
		}
		if err := store.Put("payload", value); err != nil {
			t.Fatal(err)
		}
		got, err := store.Get("payload")
		if err != nil {
			t.Fatal(err)
		}
		if got == nil {
			t.Fatalf("length %d: nil result means key not found", length)
		}
		if !bytes.Equal(got, value) {
			t.Fatalf("length %d: round trip mismatch", length)
		}
	}
}

func TestContractValueIsCopiedInBothDirections(t *testing.T) {
	store := openContractStore(t)
	source := []byte{1, 2, 3}
	if err := store.Put("k", source); err != nil {
		t.Fatal(err)
	}
	source[0] = 0xEE
	got, _ := store.Get("k")
	if !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatalf("after source mutation = %v", got)
	}
	got[0] = 0xEE
	again, _ := store.Get("k")
	if !bytes.Equal(again, []byte{1, 2, 3}) {
		t.Fatalf("after returned value mutation = %v", again)
	}
}

func TestContractOverwritesWithShorterAndLongerValues(t *testing.T) {
	store := openContractStore(t)
	if err := store.Put("k", []byte{1, 2, 3, 4, 5}); err != nil {
		t.Fatal(err)
	}
	if err := store.Put("k", []byte{7}); err != nil {
		t.Fatal(err)
	}
	got, _ := store.Get("k")
	if !bytes.Equal(got, []byte{7}) {
		t.Fatalf("after overwrite = %v", got)
	}
}

func TestContractEmptyAndUnusualKeys(t *testing.T) {
	keys := []string{"", "Key", "key", "中文键", "emoji-🔑-键", "with space", "with	tab", "a\x00b", "a\x00c", "a", "ab", "abc"}
	store := openContractStore(t)
	for index, key := range keys {
		if err := store.Put(key, []byte{byte(index + 1)}); err != nil {
			t.Fatalf("Put(%q): %v", key, err)
		}
	}
	for index, key := range keys {
		got, err := store.Get(key)
		if err != nil {
			t.Fatalf("Get(%q): %v", key, err)
		}
		if !bytes.Equal(got, []byte{byte(index + 1)}) {
			t.Fatalf("Get(%q) = %v", key, got)
		}
	}
	long := string(bytes.Repeat([]byte{'k'}, 4096))
	if err := store.Put(long, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(long); err != nil || !bytes.Equal(got, []byte{1}) {
		t.Fatalf("long key = %v, %v", got, err)
	}
}

func TestContractPersistsAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.db")
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Put("persisted", []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	got, err := second.Get("persisted")
	if err != nil || !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatalf("reopened = %v, %v", got, err)
	}
}

func TestContractConcurrentWritersOfDistinctKeys(t *testing.T) {
	store := openContractStore(t)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for index := 0; index < 100; index++ {
				key := string([]byte{'k', byte(worker), byte(index)})
				if err := store.Put(key, []byte{byte(worker), byte(index)}); err != nil {
					t.Errorf("Put: %v", err)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	for worker := 0; worker < 8; worker++ {
		for index := 0; index < 100; index++ {
			key := string([]byte{'k', byte(worker), byte(index)})
			got, err := store.Get(key)
			if err != nil || !bytes.Equal(got, []byte{byte(worker), byte(index)}) {
				t.Fatalf("Get(%q) = %v, %v", key, got, err)
			}
		}
	}
}

func TestContractConcurrentWritesAreNeverTorn(t *testing.T) {
	const length = 4096
	store := openContractStore(t)
	if err := store.Put("chaos", bytes.Repeat([]byte{0}, length)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for writer := 0; writer < 4; writer++ {
		wg.Add(1)
		go func(fill byte) {
			defer wg.Done()
			for round := 0; round < 200; round++ {
				if err := store.Put("chaos", bytes.Repeat([]byte{fill}, length)); err != nil {
					t.Errorf("Put: %v", err)
					return
				}
			}
		}(byte(writer + 1))
	}
	for reader := 0; reader < 4; reader++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < 200; round++ {
				got, err := store.Get("chaos")
				if err != nil || len(got) != length {
					t.Errorf("Get: len=%d err=%v", len(got), err)
					return
				}
				for _, value := range got {
					if value != got[0] {
						t.Errorf("torn value")
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}
