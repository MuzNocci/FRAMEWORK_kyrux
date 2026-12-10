package realtime

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"log"
	"time"

	"github.com/redis/go-redis/v9"

	"kyrux/core/security/crypton"
)

// DefaultRelayChannel é o canal Redis usado para repassar as atualizações
// entre réplicas.
const DefaultRelayChannel = "kyrux:realtime"

// redisRelay repassa as atualizações do Hub entre instâncias: cada envio é
// entregue aos clientes locais e publicado no canal; as outras instâncias
// recebem e entregam aos clientes delas. Sem o relay, um Replace só chegava
// a quem estivesse conectado na mesma réplica que o publicou.
type redisRelay struct {
	rdb      *redis.Client
	channel  string
	instance string
	cancel   context.CancelFunc
}

type relayMsg struct {
	From string          `json:"f"`
	Key  string          `json:"k"`
	Data json.RawMessage `json:"d"`
}

// EnableRedis liga o repasse entre réplicas via Redis pub/sub. Chamado pelo
// bootstrap quando REALTIME_DRIVER=redis. channel vazio usa
// DefaultRelayChannel. Chame Close (ou DisableRedis) ao encerrar.
func (h *Hub) EnableRedis(rdb *redis.Client, channel string) error {
	if channel == "" {
		channel = DefaultRelayChannel
	}
	id, err := crypton.RandomBytes(8)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	sub := rdb.Subscribe(ctx, channel)
	// Confirma a inscrição antes de devolver: mensagens publicadas depois
	// disso já chegam.
	if _, err := sub.Receive(ctx); err != nil {
		cancel()
		sub.Close()
		return err
	}
	r := &redisRelay{rdb: rdb, channel: channel, instance: hex.EncodeToString(id), cancel: cancel}
	h.mu.Lock()
	h.relay = r
	h.mu.Unlock()
	go h.relayIn(ctx, sub, r.instance)
	return nil
}

// DisableRedis desliga o repasse entre réplicas.
func (h *Hub) DisableRedis() {
	h.mu.Lock()
	r := h.relay
	h.relay = nil
	h.mu.Unlock()
	if r != nil {
		r.cancel()
	}
}

func (h *Hub) relayOut(key string, data []byte) {
	h.mu.RLock()
	r := h.relay
	h.mu.RUnlock()
	if r == nil {
		return
	}
	msg, err := json.Marshal(relayMsg{From: r.instance, Key: key, Data: data})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := r.rdb.Publish(ctx, r.channel, msg).Err(); err != nil {
		log.Printf("realtime: falha ao publicar no redis: %v", err)
	}
}

func (h *Hub) relayIn(ctx context.Context, sub *redis.PubSub, self string) {
	defer sub.Close()
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return
		case m, ok := <-ch:
			if !ok {
				return
			}
			var msg relayMsg
			if err := json.Unmarshal([]byte(m.Payload), &msg); err != nil {
				continue
			}
			if msg.From == self {
				continue // já entregue localmente
			}
			h.deliver(msg.Key, msg.Data)
		}
	}
}
