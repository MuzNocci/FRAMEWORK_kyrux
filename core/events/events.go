package events

import (
	"log"
	"runtime/debug"
	"sync"
)

type Handler func(payload any)

const (
	// DefaultWorkers é o número de goroutines fixas que executam os handlers.
	DefaultWorkers = 64
	// DefaultQueue é o tamanho da fila de handlers pendentes.
	DefaultQueue = 10_000
)

type job struct {
	event   string
	h       Handler
	payload any
}

// Bus é o EventBus interno. Os handlers rodam num pool fixo de workers com
// fila — antes, cada Publish abria uma goroutine por handler, sem teto, e um
// pico de eventos virava milhares de goroutines. Com a fila cheia, o handler
// roda na goroutine de quem publicou: isso freia o produtor (backpressure)
// sem descartar eventos e sem risco de deadlock (um handler que publica
// nunca fica esperando vaga).
type Bus struct {
	mu       sync.RWMutex
	handlers map[string][]Handler
	queue    chan job
	stop     chan struct{}
	stopOnce sync.Once
}

// NewBus cria o bus com DefaultWorkers workers e fila de DefaultQueue.
func NewBus() *Bus { return NewBusWithWorkers(DefaultWorkers, DefaultQueue) }

// NewBusWithWorkers cria o bus com o número de workers e o tamanho de fila
// informados (EVENTS_WORKERS / EVENTS_QUEUE no bootstrap).
func NewBusWithWorkers(workers, queue int) *Bus {
	if workers < 1 {
		workers = DefaultWorkers
	}
	if queue < 0 {
		queue = DefaultQueue
	}
	b := &Bus{
		handlers: make(map[string][]Handler),
		queue:    make(chan job, queue),
		stop:     make(chan struct{}),
	}
	for i := 0; i < workers; i++ {
		go b.worker()
	}
	return b
}

func (b *Bus) worker() {
	for {
		select {
		case j := <-b.queue:
			runHandler(j.event, j.h, j.payload)
		case <-b.stop:
			return
		}
	}
}

// Close encerra os workers (os handlers já em execução terminam).
func (b *Bus) Close() { b.stopOnce.Do(func() { close(b.stop) }) }

func (b *Bus) Subscribe(event string, h Handler) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers[event] = append(b.handlers[event], h)
}

// Publish entrega payload a todos os handlers do evento, de forma
// assíncrona (pelo pool). Com a fila cheia, executa na hora, no chamador.
func (b *Bus) Publish(event string, payload any) {
	b.mu.RLock()
	handlers := b.handlers[event]
	b.mu.RUnlock()

	for _, h := range handlers {
		select {
		case b.queue <- job{event: event, h: h, payload: payload}:
		default:
			runHandler(event, h, payload)
		}
	}
}

// Pending devolve quantos handlers aguardam na fila (Debug Dashboard).
func (b *Bus) Pending() int { return len(b.queue) }

// runHandler executa o handler com recover: um panic num subscriber não pode
// derrubar o processo — o middleware Recovery só cobre a goroutine do request.
func runHandler(event string, h Handler, payload any) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("events: panic em handler de %q: %v\n%s", event, r, debug.Stack())
		}
	}()
	h(payload)
}

func (b *Bus) Unsubscribe(event string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.handlers, event)
}
