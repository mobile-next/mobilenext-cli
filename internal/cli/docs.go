package cli

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const codeFence = "```\n"

func newDocsCmd(env *runtimeEnv) *cobra.Command {
	full := false
	cmd := &cobra.Command{
		Use:   "docs",
		Short: "Print the command reference on one page",
		Long: `Print the command reference as Markdown, made from the commands of this very version. Alone
it lists every command in one line each; --full has everything their --help says.

The output is Markdown even when piped.`,
		Example: `  mobilenext docs
  mobilenext docs --full > mobilenext.md`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if env.askedForJSON() {
				return usagef("docs only prints Markdown")
			}
			if full {
				return env.printText(fullReference(cmd.Root()))
			}
			return env.printText(commandIndex(cmd.Root()))
		},
	}
	cmd.Flags().BoolVar(&full, "full", false, "include descriptions, flags and examples")
	return cmd
}

// isDocumented leaves out cobra's own commands, which are the same in every CLI.
func isDocumented(cmd *cobra.Command) bool {
	return cmd.IsAvailableCommand() && cmd.Name() != "help" && cmd.Name() != "completion"
}

// leafCommands returns the commands that do something, in the order help lists them.
func leafCommands(parent *cobra.Command) []*cobra.Command {
	var leaves []*cobra.Command
	for _, cmd := range parent.Commands() {
		switch {
		case !isDocumented(cmd):
		case cmd.HasSubCommands():
			leaves = append(leaves, leafCommands(cmd)...)
		default:
			leaves = append(leaves, cmd)
		}
	}
	return leaves
}

// usageLine is the command with its arguments, without cobra's "[flags]".
func usageLine(cmd *cobra.Command) string {
	return strings.TrimSuffix(cmd.UseLine(), " [flags]")
}

func commandIndex(root *cobra.Command) string {
	var page strings.Builder
	page.WriteString("# " + root.Name() + " " + root.Version + "\n\n")
	for _, cmd := range leafCommands(root) {
		page.WriteString("- `" + usageLine(cmd) + "`: " + cmd.Short + "\n")
	}
	page.WriteString("\nRun `" + root.Name() + " docs --full`, or any command with --help, for the details.")
	return page.String()
}

func fullReference(root *cobra.Command) string {
	var page strings.Builder
	page.WriteString("# " + root.Name() + " " + root.Version + "\n\n" + root.Long + "\n\n")
	page.WriteString("Every command also takes:\n\n" + codeFence + root.PersistentFlags().FlagUsages() + codeFence)
	for _, cmd := range root.Commands() {
		if cmd.IsAdditionalHelpTopicCommand() {
			page.WriteString("\n" + cmd.Long + "\n")
		}
	}
	writeReference(&page, root, root)
	return strings.TrimRight(page.String(), "\n")
}

func writeReference(page *strings.Builder, root, parent *cobra.Command) {
	for _, cmd := range parent.Commands() {
		if !isDocumented(cmd) {
			continue
		}
		page.WriteString("\n## " + cmd.CommandPath() + "\n\n")
		if cmd.Long != "" {
			page.WriteString(cmd.Long + "\n")
		} else {
			page.WriteString(cmd.Short + ".\n")
		}
		// A group only prints help, so its usage and flags say nothing its commands do not.
		if !cmd.HasSubCommands() {
			page.WriteString("\n" + codeFence + usageLine(cmd) + "\n")
			if flags := ownFlags(root, cmd); flags != "" {
				page.WriteString("\n" + flags)
			}
			page.WriteString(codeFence)
		}
		if cmd.Example != "" {
			page.WriteString("\nExamples:\n\n" + codeFence + cmd.Example + "\n" + codeFence)
		}
		writeReference(page, root, cmd)
	}
}

// ownFlags describes the flags of cmd that not every command has. Repeating the global ones
// is most of the length of other tools' references.
func ownFlags(root, cmd *cobra.Command) string {
	flags := pflag.NewFlagSet(cmd.Name(), pflag.ContinueOnError)
	add := func(flag *pflag.Flag) {
		if flag.Name != "help" && root.PersistentFlags().Lookup(flag.Name) == nil {
			flags.AddFlag(flag)
		}
	}
	cmd.LocalFlags().VisitAll(add)
	cmd.InheritedFlags().VisitAll(add)
	return flags.FlagUsages()
}
