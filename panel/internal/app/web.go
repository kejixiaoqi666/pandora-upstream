package app

import (
	"crypto/sha256"
	"fmt"
	"os"

	"github.com/aegispanel/aegis/internal/pkg/webapp"
	"github.com/spf13/cobra"
)

func webBuild() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(buildVersion+"\x00"+buildCommit)))
}

func newWebCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "web status | install ARCHIVE ID | rollback ID|embedded",
		Short: "按已验签的清单摘要切换双端前端",
		RunE: func(cmd *cobra.Command, args []string) error {
			s := webapp.Releases{Dir: os.Getenv("PANDORA_WEB_ROOT"), Build: webBuild()}
			id, err := s.Deploy(args)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), id)
			return err
		},
	}
}
