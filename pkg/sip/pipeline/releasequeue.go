// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package pipeline

import (
	"sync"
	"time"
)

type releaseItem struct {
	key  string
	run  func()
	done chan struct{}
}

type releaseQueue struct {
	mu      sync.Mutex
	items   []releaseItem
	pending map[string]chan struct{}
	running bool
}

func (q *releaseQueue) add(key string, run func()) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil {
		q.pending = make(map[string]chan struct{})
	}
	done := make(chan struct{})
	q.pending[key] = done
	q.items = append(q.items, releaseItem{key: key, run: run, done: done})
	if !q.running {
		q.running = true
		go q.drain()
	}
}

func (q *releaseQueue) drain() {
	for {
		q.mu.Lock()
		if len(q.items) == 0 {
			q.running = false
			q.mu.Unlock()
			return
		}
		item := q.items[0]
		q.items = q.items[1:]
		q.mu.Unlock()

		item.run()

		q.mu.Lock()
		if q.pending[item.key] == item.done {
			delete(q.pending, item.key)
		}
		q.mu.Unlock()
		close(item.done)
	}
}

func (q *releaseQueue) wait(key string, timeout time.Duration) bool {
	q.mu.Lock()
	done := q.pending[key]
	q.mu.Unlock()
	if done == nil {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func (q *releaseQueue) waitAll(timeout time.Duration) bool {
	q.mu.Lock()
	pending := make([]chan struct{}, 0, len(q.pending))
	for _, done := range q.pending {
		pending = append(pending, done)
	}
	q.mu.Unlock()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for _, done := range pending {
		select {
		case <-done:
		case <-timer.C:
			return false
		}
	}
	return true
}
