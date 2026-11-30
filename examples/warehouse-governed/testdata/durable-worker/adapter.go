package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"time"

	"gosplash.dev/splash/internal/vm"
)

type adapterOutput struct {
	buffer bytes.Buffer
}

func (output *adapterOutput) Write(data []byte) (int, error) {
	if len(data) > maxAdapterBytes-output.buffer.Len() {
		return 0, errors.New("durable store reply exceeds the byte limit")
	}
	return output.buffer.Write(data)
}

func (config workerConfig) reserve(ctx context.Context, request vm.DurableReservationBatchRequest) (vm.DurableReservationBatchReply, error) {
	data, err := config.callStore(ctx, adapterRequest(request))
	if err != nil {
		return vm.DurableReservationBatchReply{}, err
	}
	return decodeAdapterReply(data)
}

func (config adapterConfig) callStore(ctx context.Context, request requestJSON) ([]byte, error) {
	data, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var output adapterOutput
	command := exec.CommandContext(ctx, config.python, "-B", config.adapter, "reserve", config.database)
	command.Env = []string{}
	command.Stdin = bytes.NewReader(append(data, '\n'))
	command.Stdout = &output
	command.Stderr = io.Discard
	command.WaitDelay = time.Second
	if err := command.Run(); err != nil {
		return nil, err
	}
	return output.buffer.Bytes(), nil
}
