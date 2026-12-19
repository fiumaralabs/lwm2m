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
}

func TestFirmwareCloseConcurrentEnqueue(t *testing.T) {
	f := NewFirmware(New(Config{}), FirmwareConfig{})
	started, release := make(chan struct{}), make(chan struct{})
	f.enqueue(func() { close(started); <-release })
	<-started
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
}
