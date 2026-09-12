package channelmutex

type Mutex struct {
	ch chan struct{}
}

func New() *Mutex {
	m := &Mutex{ch: make(chan struct{}, 1)}
	m.ch <- struct{}{}
	return m
}

func (m *Mutex) C() <-chan struct{} {
	return m.ch
}

func (m *Mutex) Lock() {
	<-m.ch
}

func (m *Mutex) Unlock() {
	m.ch <- struct{}{}
}