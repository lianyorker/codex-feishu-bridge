//go:build windows

package winservice

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/windows/svc"
)

type RunFunc func(context.Context) error

func Run(name string, run RunFunc) (bool, error) {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return false, err
	}
	if !isService {
		return false, nil
	}
	if name == "" || run == nil {
		return true, errors.New("Windows service name and runner are required")
	}
	err = svc.Run(name, &handler{run: run})
	return true, err
}

type handler struct {
	run RunFunc
}

func (h *handler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- h.run(ctx) }()
	status := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	changes <- status
	for {
		select {
		case err := <-result:
			if err != nil {
				return false, 1
			}
			return false, 0
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				changes <- status
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				cancel()
				select {
				case err := <-result:
					if err != nil {
						return false, 1
					}
					return false, 0
				case <-time.After(30 * time.Second):
					return false, 1
				}
			}
		}
	}
}
