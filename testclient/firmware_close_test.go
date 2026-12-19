package testclient

import (
	"sync"
	"testing"
	"time"
)

func TestFirmwareClose(t *testing.T) {
	f := NewFirmware(New(Config{}), FirmwareConfig{})
	f.Close()
	select {
	case <-f.workerDone:
	case <-time.After(time.Second):
		t.Fatal("firmware worker did not exit")
	}
	f.Close()
	f.store(setState(0, 0))
	for i := 0; i < 128; i++ {
		f.enqueue(func() {})
	}
	if n := len(f.work); n != 0 {
		t.Fatalf("after Close, queue retained %d items", n)
	}
}

func TestFirmwareCloseConcurrentEnqueue(t *testing.T) {
	f := NewFirmware(New(Config{}), FirmwareConfig{})
	started, release := make(chan struct{}), make(chan struct{})
	f.enqueue(func() { close(started); <-release })
	<-started
	for i := 0; i < cap(f.work); i++ {
		f.enqueue(func() {})
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				f.enqueue(func() {})
			}
		}()
	}
	closed := make(chan struct{})
	go func() { f.Close(); close(closed) }()
	<-f.stop
	select {
	case <-closed:
		t.Fatal("Close returned before running work finished")
	default:
	}
	close(release)
	wg.Wait()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	if n := len(f.work); n != 0 {
		t.Fatalf("after concurrent enqueue and Close, queue retained %d items", n)
	}
}
