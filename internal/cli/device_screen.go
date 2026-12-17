package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	formatPNG  = "png"
	formatJPEG = "jpeg"
	maxQuality = 100
)

type screenshotFlags struct {
	output  string
	clip    string
	options api.ScreenshotOptions
}

type screenshotResult struct {
	Path   string `json:"path"`
	Format string `json:"format"`
	Bytes  int    `json:"bytes"`
}

func newDeviceScreenshotCmd(env *runtimeEnv) *cobra.Command {
	flags := &screenshotFlags{}
	cmd := &cobra.Command{
		Use:   "screenshot",
		Short: "Save a picture of the screen",
		Long: `Save a picture of the screen, as screenshot-<time>.png unless --output says otherwise. A
file of that name is replaced. With --output - the image goes to stdout, and nothing else
does.

To find something to tap, ` + "`mobilenext device snapshot`" + ` is faster and more exact.

JSON: {"path","format","bytes"}`,
		Example: `  mobilenext device screenshot -o home.png
  mobilenext device screenshot -o small.jpg --max-size 800 --quality 80`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := flags.check(cmd, env); err != nil {
				return err
			}
			control, err := env.control(cmd.Context())
			if err != nil {
				return err
			}
			image, err := control.Screenshot(cmd.Context(), flags.options)
			if err != nil {
				return err
			}
			return flags.save(env, image)
		},
	}
	deviceFlag(env, cmd)
	cmd.Flags().StringVarP(&flags.output, "output", "o", "", "`path` to save to, or - for stdout")
	cmd.Flags().StringVarP(&flags.options.Format, "format", "f", "", "`png|jpeg` (default: from the --output extension, else png)")
	cmd.Flags().IntVarP(&flags.options.Quality, "quality", "q", 0, "JPEG quality, 1 to 100 (default 90)")
	cmd.Flags().Float64Var(&flags.options.Scale, "scale", 0, "shrink to this fraction, such as 0.5")
	cmd.Flags().IntVar(&flags.options.MaxSize, "max-size", 0, "shrink so neither side is longer than this many `pixels`")
	cmd.Flags().StringVar(&flags.clip, "clip", "", "keep only this area: `x,y,width,height`")
	return cmd
}

func (f *screenshotFlags) check(cmd *cobra.Command, env *runtimeEnv) error {
	if f.output == stdoutPath && env.OutTerminal {
		return usagef("refusing to write an image to the terminal; redirect stdout")
	}
	if f.options.Format == "" {
		f.options.Format = formatPNG
		if extension := strings.ToLower(filepath.Ext(f.output)); extension == ".jpg" || extension == ".jpeg" {
			f.options.Format = formatJPEG
		}
	}
	if f.clip != "" {
		clip, err := parseClip(f.clip)
		if err != nil {
			return err
		}
		f.options.Clip = clip
	}
	return checkImage(cmd, f.options)
}

func checkImage(cmd *cobra.Command, options api.ScreenshotOptions) error {
	if options.Format != formatPNG && options.Format != formatJPEG {
		return usagef("--format must be png or jpeg, not %q", options.Format)
	}
	given := cmd.Flags().Changed
	switch {
	case given("quality") && !isJPEGQuality(options):
		return usagef("--quality must be from 1 to %d, and only applies to jpeg", maxQuality)
	// Written so that NaN fails too.
	case given("scale") && !(options.Scale > 0 && options.Scale <= 1):
		return usagef("--scale must be more than 0 and at most 1")
	case given("max-size") && options.MaxSize < 1:
		return usagef("--max-size must be at least 1")
	default:
		return nil
	}
}

func isJPEGQuality(options api.ScreenshotOptions) bool {
	return options.Format == formatJPEG && options.Quality >= 1 && options.Quality <= maxQuality
}

func parseClip(text string) (*api.Rect, error) {
	rect := api.Rect{}
	fields := []*int{&rect.X, &rect.Y, &rect.Width, &rect.Height}
	parts := strings.Split(text, ",")
	if len(parts) != len(fields) {
		return nil, usagef("--clip must be x,y,width,height, not %q", text)
	}
	for i, part := range parts {
		value, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || value < 0 {
			return nil, usagef("--clip must be x,y,width,height, not %q", text)
		}
		*fields[i] = value
	}
	if rect.Width == 0 || rect.Height == 0 {
		return nil, usagef("--clip needs a width and a height")
	}
	return &rect, nil
}

func (f *screenshotFlags) save(env *runtimeEnv, image []byte) error {
	write := func(w io.Writer) error {
		if _, err := w.Write(image); err != nil {
			return fmt.Errorf("write the screenshot: %w", err)
		}
		return nil
	}
	if f.output == stdoutPath {
		return write(env.Out)
	}
	path := f.output
	if path == "" {
		path = "screenshot-" + time.Now().Format("20060102-150405.000") + "." + f.options.Format
	}
	if err := writeAtomically(path, true, write); err != nil {
		return err
	}
	return env.print(
		screenshotResult{Path: path, Format: f.options.Format, Bytes: len(image)},
		[][]string{{"Saved " + path + " (" + formatSize(int64(len(image))) + ")."}},
	)
}

func newDeviceSnapshotCmd(env *runtimeEnv) *cobra.Command {
	full := false
	cmd := &cobra.Command{
		Use:   "snapshot",
		Short: "Print what is on the screen, with refs to tap",
		Long: `Print what is on the screen as text, one element per line:

  @e7 [Button] "Add" #add-button (disabled)

Pass a ref such as @e7 to ` + "`mobilenext device io tap`" + `. Refs hold until the screen changes.

The output is text even when piped. --json has every field, including positions.

JSON: {"elements":[{"ref","type","label","text","rect":{"x","y","width","height"},"children",...}]}`,
		Example: `  mobilenext device snapshot
  mobilenext device snapshot --json`,
		Args: exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			control, err := env.control(cmd.Context())
			if err != nil {
				return err
			}
			snapshot, text, err := env.readScreen(cmd.Context(), control, full)
			if err != nil {
				return err
			}
			if snapshot != nil {
				return env.print(snapshot, nil)
			}
			return env.printText(text)
		},
	}
	deviceFlag(env, cmd)
	cmd.Flags().BoolVar(&full, "full", false, "include the keyboard and the status bar; io does not know the refs this gives")
	return cmd
}

// readScreen reads the screen as `device snapshot` prints it: every field when --json asks for
// them, and otherwise the text, which is meant for programs too. Exactly one of the two is set.
func (e *runtimeEnv) readScreen(ctx context.Context, control *api.Control, full bool) (*api.Snapshot, string, error) {
	if e.askedForJSON() {
		snapshot, err := control.Snapshot(ctx, full)
		return snapshot, "", err
	}
	text, err := control.SnapshotText(ctx, full)
	return nil, strings.TrimRight(text, "\n"), err
}

func newDeviceURLCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "url <url>",
		Short: "Open a link or deep link",
		Long:  "Open a link in the app that handles it: https, a deep link, or a scheme such as tel.",
		Example: `  mobilenext device url https://example.com
  mobilenext device url "myapp://checkout?id=42"`,
		Args: exactArgs("url"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if link, err := url.Parse(args[0]); err != nil || link.Scheme == "" {
				return usagef("%q is not a URL; it needs a scheme, such as https://", args[0])
			}
			return env.act(cmd.Context(), func(control *api.Control) (string, error) {
				return "Opened " + args[0] + ".", control.OpenURL(cmd.Context(), args[0])
			})
		},
	}
	deviceFlag(env, cmd)
	return cmd
}

func newDeviceOrientationCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{Use: "orientation", Short: "Read or change the screen's orientation"}
	addCommands(cmd,
		&cobra.Command{
			Use:   "get",
			Short: "Print portrait or landscape",
			Long:  "Print portrait or landscape.\n\nJSON: {\"orientation\"}",
			Args:  exactArgs(),
			RunE: func(cmd *cobra.Command, _ []string) error {
				control, err := env.control(cmd.Context())
				if err != nil {
					return err
				}
				orientation, err := control.Orientation(cmd.Context())
				if err != nil {
					return err
				}
				return env.print(map[string]string{"orientation": orientation}, [][]string{{orientation}})
			},
		},
		&cobra.Command{
			Use:     "set <portrait|landscape>",
			Short:   "Rotate the screen",
			Example: `  mobilenext device orientation set landscape`,
			Args:    exactArgs("portrait|landscape"),
			RunE: func(cmd *cobra.Command, args []string) error {
				if args[0] != "portrait" && args[0] != "landscape" {
					return usagef("orientation is portrait or landscape, not %q", args[0])
				}
				return env.act(cmd.Context(), func(control *api.Control) (string, error) {
					return "Set the orientation to " + args[0] + ".", control.SetOrientation(cmd.Context(), args[0])
				})
			},
		},
	)
	deviceFlag(env, cmd)
	return cmd
}
