package target

import (
	"runtime"
	"sync"
)

// workerWalkPool is a fixed-size worker pool with an unbounded internal LIFO
// queue, used by lint-target discovery to walk directory trees with a bounded
// number of live goroutines. Properties:
//
//   - At most `workers` goroutines exist concurrently.
//   - submitMany never blocks (queue grows as needed; total memory ~ peak
//     queue size, bounded by FS branching × depth).
//   - run() returns once all submitted work and all transitively submitted
//     work have completed. Detection: when every worker is simultaneously
//     idle and the queue is empty.
//
// workers=1 degenerates to an effectively serial DFS-style traversal (LIFO
// pops the most recently submitted item); the only goroutine is the worker
// itself. This is what --singleThreaded relies on.
type workerWalkPool[T any] struct {
	mu      sync.Mutex
	cond    *sync.Cond
	queue   []T
	idle    int
	workers int
	done    bool
}

func newWorkerWalkPool[T any](workers int) *workerWalkPool[T] {
	if workers < 1 {
		workers = 1
	}
	p := &workerWalkPool[T]{workers: workers}
	p.cond = sync.NewCond(&p.mu)
	return p
}

// submitMany appends items to the queue and wakes idle workers. Safe to call
// from any goroutine.
func (p *workerWalkPool[T]) submitMany(items []T) {
	if len(items) == 0 {
		return
	}
	p.mu.Lock()
	p.queue = append(p.queue, items...)
	p.mu.Unlock()
	if len(items) == 1 {
		p.cond.Signal()
	} else {
		p.cond.Broadcast()
	}
}

// take pops a job from the queue, blocking if empty. Returns (zero, false)
// only when the queue is empty AND every worker is simultaneously idle —
// which means no more work will ever appear.
func (p *workerWalkPool[T]) take() (T, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		if len(p.queue) > 0 {
			n := len(p.queue) - 1
			item := p.queue[n]
			var zero T
			p.queue[n] = zero
			p.queue = p.queue[:n]
			return item, true
		}
		p.idle++
		if p.idle == p.workers {
			p.done = true
			p.cond.Broadcast()
			var zero T
			return zero, false
		}
		p.cond.Wait()
		if p.done {
			var zero T
			return zero, false
		}
		p.idle--
	}
}

// run drives the worker pool. Each worker pulls jobs and calls
// work(workerID, item), which returns the child jobs to enqueue. Returns when
// all reachable work is processed.
//
// When workers == 1, runs the loop on the calling goroutine directly — no
// goroutines are spawned at all. This is what --singleThreaded relies on:
// callers can rely on the Go side spawning no extra goroutines.
func (p *workerWalkPool[T]) run(work func(workerID int, item T) []T) {
	if p.workers == 1 {
		for {
			item, ok := p.take()
			if !ok {
				return
			}
			p.submitMany(work(0, item))
		}
	}
	var wg sync.WaitGroup
	for workerID := range p.workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for {
				item, ok := p.take()
				if !ok {
					return
				}
				p.submitMany(work(id, item))
			}
		}(workerID)
	}
	wg.Wait()
}

func targetWalkWorkers(singleThreaded bool) int {
	if singleThreaded {
		return 1
	}
	workers := runtime.GOMAXPROCS(0)
	if workers < 2 {
		return 2
	}
	return workers
}

// walkPool specializes workerWalkPool for string directory paths.
type walkPool struct {
	*workerWalkPool[string]
}

func newWalkPool(workers int) *walkPool {
	return &walkPool{workerWalkPool: newWorkerWalkPool[string](workers)}
}

func (p *walkPool) run(work func(string) []string) {
	p.workerWalkPool.run(func(_ int, dir string) []string {
		return work(dir)
	})
}
