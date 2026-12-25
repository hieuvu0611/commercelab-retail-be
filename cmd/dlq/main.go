package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/config"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/db"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/eventconsumer"
	"github.com/hieuvu0611/commercelab-retail-be/pkg/outbox"
)

const (
	commandTimeout = 5 * time.Minute
	usage          = "usage: dlq list|replay -group <group> [-limit n] | dlq outbox-replay -table <schema.outbox_events> [-event <id>]"
)

type command struct {
	name, group, table, event string
	limit                     int
}

func parseCommand(args []string) (command, error) {
	if len(args) == 0 {
		return command{}, errors.New(usage)
	}
	cmd := command{name: args[0]}
	flags := flag.NewFlagSet(cmd.name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&cmd.group, "group", "", "consumer group")
	flags.StringVar(&cmd.table, "table", "", "outbox table")
	flags.StringVar(&cmd.event, "event", "", "event id")
	flags.IntVar(&cmd.limit, "limit", 0, "maximum messages")
	if err := flags.Parse(args[1:]); err != nil {
		return command{}, fmt.Errorf("%v: %s", err, usage)
	}
	switch {
	case (cmd.name == "list" || cmd.name == "replay") && cmd.group != "":
	case cmd.name == "outbox-replay" && cmd.table != "":
	default:
		return command{}, errors.New(usage)
	}
	return cmd, nil
}

func run(ctx context.Context, cmd command, out io.Writer) error {
	brokers := config.EnvOrDefault("REDPANDA_BROKERS", "localhost:19092")
	switch cmd.name {
	case "list":
		parked, err := eventconsumer.ListParked(ctx, brokers, cmd.group)
		if err != nil {
			return err
		}
		for _, message := range parked {
			if err := json.NewEncoder(out).Encode(message); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "%d parked message(s) for %s\n", len(parked), cmd.group)
	case "replay":
		moved, err := eventconsumer.Replay(ctx, brokers, cmd.group, cmd.limit)
		fmt.Fprintf(out, "replayed %d message(s) of %s\n", moved, cmd.group)
		return err
	default:
		dsn := os.Getenv("DLQ_DATABASE_URL")
		if dsn == "" {
			return errors.New("DLQ_DATABASE_URL must point at the schema that owns the table")
		}
		pool, err := db.ConnectPostgres(ctx, dsn)
		if err != nil {
			return err
		}
		defer pool.Close()
		rows, err := outbox.ReplayParked(ctx, pool, cmd.table, cmd.event)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%d row(s) of %s are pending again\n", rows, cmd.table)
	}
	return nil
}

func main() {
	cmd, err := parseCommand(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	if err := run(ctx, cmd, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
