package ctl

import (
	"context"

	"github.com/urfave/cli/v3"
	"google.golang.org/grpc"

	"github.com/pseudomuto/tmprl-connector/controlplane/internal/ctl/config"
)

// ConnForTest runs Env.conn the way a command would, with the real global
// flags, and returns what it returned. args are the global flags.
func ConnForTest(ctx context.Context, env Env, args ...string) (*grpc.ClientConn, *config.Context, error) {
	var (
		conn *grpc.ClientConn
		c    *config.Context
	)

	root := NewCommand(env)
	root.Commands = append(root.Commands, &cli.Command{
		Name: "probe",
		Action: func(ctx context.Context, cmd *cli.Command) (err error) {
			conn, c, err = env.conn(ctx, cmd)
			return err
		},
	})

	err := root.Run(ctx, append(append([]string{"ctl"}, args...), "probe"))
	return conn, c, err
}
