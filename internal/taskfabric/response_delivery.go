package taskfabric

import (
	"context"
	"sync"
	"time"
)

const responseWorkers = 4

type deliveryJob struct {
	key     string
	run     func(context.Context) bool // true means retry, without re-running a mutation
	due     time.Time
	backoff time.Duration
}

type responseDelivery struct {
	mu        sync.Mutex
	wg        sync.WaitGroup
	jobs      []*deliveryJob
	active    map[string]bool
	changed   chan struct{}
	processor *commandProcessor
	observer  *serviceObserver
}

func startResponseDelivery(ctx context.Context, p *commandProcessor, o *serviceObserver) *responseDelivery {
	d := &responseDelivery{processor: p, observer: o, changed: make(chan struct{}), active: make(map[string]bool)}
	for range responseWorkers {
		d.wg.Add(1)
		go func() {
			defer d.wg.Done()
			d.work(ctx)
		}()
	}
	return d
}

func (d *responseDelivery) enqueue(record *CommandRecord) {
	key := record.EventID
	if key == "" {
		key = "transient:" + record.Command.ID.Hex()
	}
	_ = d.submit(key, nil, func(ctx context.Context) bool {
		start := time.Now()
		if err := d.processor.deliverResponse(ctx, record); err != nil {
			d.processor.report("deliver_response", err, &record.Command)
			return record.EventID != ""
		}
		d.observer.recordProcessed(&record.Source, time.Since(start))
		return false
	})
}

func (d *responseDelivery) submit(key string, stage func() error, run func(context.Context) bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active[key] {
		return nil
	}
	if stage != nil {
		if err := stage(); err != nil {
			return err
		}
	}
	d.active[key] = true
	d.observer.addPending(1)
	d.jobs = append(d.jobs, &deliveryJob{key: key, run: run})
	d.signal()
	return nil
}

func (d *responseDelivery) signal() {
	close(d.changed)
	d.changed = make(chan struct{})
}

func (d *responseDelivery) work(ctx context.Context) {
	for ctx.Err() == nil {
		d.mu.Lock()
		changed := d.changed
		var next time.Time
		var job *deliveryJob
		now := time.Now()
		for i, candidate := range d.jobs {
			if !candidate.due.After(now) {
				job = candidate
				copy(d.jobs[i:], d.jobs[i+1:])
				d.jobs[len(d.jobs)-1] = nil
				d.jobs = d.jobs[:len(d.jobs)-1]
				break
			}
			if next.IsZero() || candidate.due.Before(next) {
				next = candidate.due
			}
		}
		d.mu.Unlock()
		if job == nil {
			var timer *time.Timer
			var due <-chan time.Time
			if !next.IsZero() {
				timer = time.NewTimer(time.Until(next))
				due = timer.C
			}
			select {
			case <-ctx.Done():
			case <-changed:
			case <-due:
			}
			if timer != nil {
				timer.Stop()
			}
			continue
		}
		retry := job.run(ctx)
		d.mu.Lock()
		if retry {
			job.backoff = min(time.Minute, max(time.Second, 2*job.backoff))
			job.due = time.Now().Add(job.backoff)
			d.jobs = append(d.jobs, job)
			d.signal()
		} else {
			delete(d.active, job.key)
			d.observer.addPending(-1)
			d.signal()
		}
		d.mu.Unlock()
	}
}
