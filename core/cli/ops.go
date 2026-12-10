package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"kyrux/core/bootstrap"
	"kyrux/core/environment"
	"kyrux/core/queue"
	"kyrux/core/settings"
)

// runOps despacha os comandos schedule:* e queue:*.
func runOps(command string, args []string) error {
	switch command {
	case "schedule:list", "schedule:run", "schedule:work":
		fw, err := bootstrap.Init(".env")
		if err != nil {
			return err
		}
		defer fw.Close()
		switch command {
		case "schedule:list":
			return scheduleList(fw)
		case "schedule:run":
			if len(args) < 1 {
				return errors.New("uso: schedule:run <nome-da-tarefa>")
			}
			fmt.Printf("Rodando %s...\n", args[0])
			if err := fw.Schedule.RunNow(context.Background(), args[0]); err != nil {
				return err
			}
			fmt.Println("Concluída.")
			return nil
		default:
			return scheduleWork(fw)
		}
	case "queue:failed", "queue:retry", "queue:forget", "queue:flush":
		q, err := openQueueProducer()
		if err != nil {
			return err
		}
		defer q.Close()
		return queueOps(q, command, args)
	}
	return fmt.Errorf("comando desconhecido: %s", command)
}

func scheduleList(fw *bootstrap.Framework) error {
	tasks := fw.Schedule.Tasks()
	if len(tasks) == 0 {
		fmt.Println("Nenhuma tarefa agendada (registre com fw.Schedule no Register do app).")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "TAREFA\tQUANDO\tPRÓXIMA")
	for _, t := range tasks {
		fmt.Fprintf(w, "%s\t%s\t%s\n", t.Name, t.Spec, t.Next.Format("2006-01-02 15:04 MST"))
	}
	return w.Flush()
}

// scheduleWork roda só o agendador (sem servidor HTTP) até Ctrl+C — útil
// para um processo dedicado às tarefas.
func scheduleWork(fw *bootstrap.Framework) error {
	fmt.Printf("Agendador rodando com %d tarefa(s). Ctrl+C para parar.\n", len(fw.Schedule.Tasks()))
	fw.Schedule.Start()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	fmt.Println("\nParando (esperando tarefas em andamento)...")
	return nil
}

// openQueueProducer conecta à fila Redis sem workers. As falhas da fila em
// memória só existem dentro do processo do servidor.
func openQueueProducer() (*queue.Queue, error) {
	if err := environment.Load(".env"); err != nil {
		return nil, err
	}
	cfg := settings.Load()
	if !cfg.Queue.Enabled || cfg.Queue.Driver != "redis" {
		return nil, errors.New("os comandos queue:* precisam de QUEUE_ENABLED=true e QUEUE_DRIVER=redis — na fila em memória as falhas só existem no processo do servidor (use fw.Queue.Failed() no código)")
	}
	return queue.NewRedisProducer(cfg.Queue.Addr, cfg.Queue.Password, 0)
}

func queueOps(q *queue.Queue, command string, args []string) error {
	switch command {
	case "queue:failed":
		jobs, err := q.Failed().All()
		if err != nil {
			return err
		}
		if len(jobs) == 0 {
			fmt.Println("Nenhuma tarefa falha.")
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tTAREFA\tTENTATIVAS\tFALHOU EM\tERRO")
		for _, j := range jobs {
			name := j.Name
			if len(j.Chain) > 0 {
				name += fmt.Sprintf(" (+%d encadeadas)", len(j.Chain))
			}
			msg := strings.ReplaceAll(j.Error, "\n", " ")
			if len(msg) > 80 {
				msg = msg[:80] + "…"
			}
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\n", j.ID, name, j.Attempts, j.FailedAt.Local().Format(time.DateTime), msg)
		}
		return w.Flush()
	case "queue:retry":
		if len(args) < 1 {
			return errors.New("uso: queue:retry <id|all>")
		}
		if args[0] == "all" {
			n, err := q.RetryAll()
			fmt.Printf("%d tarefa(s) reenfileirada(s).\n", n)
			return err
		}
		for _, id := range args {
			if err := q.Retry(id); err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
			fmt.Printf("%s reenfileirada.\n", id)
		}
		return nil
	case "queue:forget":
		if len(args) < 1 {
			return errors.New("uso: queue:forget <id>")
		}
		for _, id := range args {
			if err := q.Forget(id); err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
			fmt.Printf("%s apagada.\n", id)
		}
		return nil
	case "queue:flush":
		if err := q.FlushFailed(); err != nil {
			return err
		}
		fmt.Println("Registro de falhas esvaziado.")
		return nil
	}
	return nil
}
