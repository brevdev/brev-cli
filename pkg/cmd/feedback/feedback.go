package feedback

import (
	"github.com/brevdev/brev-cli/pkg/analytics"
	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/brevdev/brev-cli/pkg/terminal"
	"github.com/spf13/cobra"
)

type FeedbackStore interface {
	GetCurrentUser() (*entity.User, error)
}

func NewCmdFeedback(t *terminal.Terminal, _ FeedbackStore) *cobra.Command {
	cmd := &cobra.Command{
		Annotations:           map[string]string{"configuration": ""},
		Use:                   "feedback [message]",
		DisableFlagsInUseLine: true,
		Short:                 "Find where to send feedback to the Brev team",
		Long:                  "Use Help Center in the Brev console to send feedback, bug reports, or feature requests. Feedback text is not submitted from the CLI.",
		Example:               "brev feedback",
		RunE: func(_ *cobra.Command, _ []string) error {
			analytics.CaptureFeedback("", "")

			t.Vprintf("%s", t.Green("Feedback text is not submitted from the CLI. Please use Help Center in the Brev console to send your feedback.\n"))
			return nil
		},
	}

	// Accept the old option so existing invocations still receive the handoff.
	cmd.Flags().StringP("message", "m", "", "Use Help Center in the Brev console to submit feedback instead")

	return cmd
}
