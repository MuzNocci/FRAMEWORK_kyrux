package queue

import (
	"fmt"
	"time"
)

// Job é uma tarefa de um encadeamento.
type Job struct {
	Name    string `json:"name"`
	Payload any    `json:"payload"`
}

// Chain enfileira jobs em sequência: cada um só entra na fila depois que o
// anterior termina sem erro (já contando os retries). Se um falhar de vez,
// os seguintes não rodam — e vão junto para o registro de falhas, então um
// Retry continua a sequência de onde parou.
//
//	q.Chain(
//	    queue.Job{Name: "video.converter", Payload: id},
//	    queue.Job{Name: "video.miniatura", Payload: id},
//	    queue.Job{Name: "video.avisar", Payload: id},
//	)
func (q *Queue) Chain(jobs ...Job) error {
	if len(jobs) == 0 {
		return nil
	}
	q.mu.RLock()
	closed := q.closed
	var missing string
	for _, j := range jobs {
		if _, ok := q.handlers[j.Name]; !ok {
			missing = j.Name
			break
		}
	}
	q.mu.RUnlock()
	if closed {
		return ErrQueueClosed
	}
	if missing != "" {
		return fmt.Errorf("%w: %q", ErrNoHandler, missing)
	}
	return q.enqueueTask(task{name: jobs[0].Name, payload: jobs[0].Payload, chain: jobs[1:], enqueuedAt: time.Now()})
}
