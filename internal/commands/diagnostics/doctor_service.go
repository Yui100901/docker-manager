package diagnostics

import (
	"context"
	"github.com/Yui100901/docker-manager/sdk/engine"

	"docker-manager/internal/docker"

	mobyclient "github.com/moby/moby/client"
)

type doctorDockerService interface {
	Ping(ctx context.Context) (mobyclient.PingResult, error)
	ServerVersion(ctx context.Context) (mobyclient.ServerVersionResult, error)
	DaemonHost() string
	ClientVersion() string
}

var newDoctorDockerService = func() (doctorDockerService, docker.ConnectionInfo, error) {
	cli, info, err := docker.NewMobyClientWithInfo()
	if err != nil {
		return nil, info, err
	}
	return &dockerDoctorService{cli: cli}, info, nil
}

type dockerDoctorService struct {
	cli *mobyclient.Client
}

func (s *dockerDoctorService) Ping(ctx context.Context) (mobyclient.PingResult, error) {
	return (engine.Reader{Client: s.cli}).Ping(ctx)
}

func (s *dockerDoctorService) ServerVersion(ctx context.Context) (mobyclient.ServerVersionResult, error) {
	return (engine.Reader{Client: s.cli}).ServerVersion(ctx)
}

func (s *dockerDoctorService) DaemonHost() string {
	return s.cli.DaemonHost()
}

func (s *dockerDoctorService) ClientVersion() string {
	return s.cli.ClientVersion()
}
