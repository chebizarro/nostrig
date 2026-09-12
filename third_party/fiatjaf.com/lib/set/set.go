package set

type Set[T comparable] struct {
	p *data[T]
}

type data[T comparable] struct {
	items map[T]struct{}
	slice []T
}

func NewEmptySliceSetReusing[T comparable](slice []T) Set[T] {
	return Set[T]{p: &data[T]{
		items: make(map[T]struct{}, len(slice)),
		slice: slice[:0],
	}}
}

func (s Set[T]) Add(v T) {
	if _, ok := s.p.items[v]; !ok {
		s.p.items[v] = struct{}{}
		s.p.slice = append(s.p.slice, v)
	}
}

func (s Set[T]) Remove(v T) {
	if _, ok := s.p.items[v]; ok {
		delete(s.p.items, v)
		for i, item := range s.p.slice {
			if item == v {
				s.p.slice = append(s.p.slice[:i], s.p.slice[i+1:]...)
				break
			}
		}
	}
}

func (s Set[T]) Len() int {
	return len(s.p.items)
}

func (s Set[T]) Slice() []T {
	return s.p.slice
}

func (s Set[T]) Has(v T) bool {
	_, ok := s.p.items[v]
	return ok
}