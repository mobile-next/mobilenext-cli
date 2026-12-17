package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mobile-next/mobilenext-cli/internal/api"
)

const (
	defaultLongPress = 500 * time.Millisecond
	defaultDrag      = 800 * time.Millisecond
	defaultPinch     = 300 * time.Millisecond
	// maxGesture stays inside the server's 30-second limit on one command.
	maxGesture = 20 * time.Second

	// startAndEnd is how many places a swipe or a drag names.
	startAndEnd = 2
)

var errStaleRef = errors.New("no such ref on the screen")

// done is the output of a command that has nothing to report.
type done struct {
	Status string `json:"status"`
}

func (e *runtimeEnv) printDone(message string) error {
	return e.print(done{Status: "ok"}, [][]string{{message}})
}

func newDeviceIOCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "io",
		Short: "Tap, type and press buttons",
		Long: `Tap, type and press buttons.

A place on the screen is x,y, or a ref such as @e5 from ` + "`mobilenext device snapshot`" + `. A ref is
looked up on the screen as it is now, so take a new snapshot after the screen changes.

--snapshot prints the screen once the action is done, as ` + "`mobilenext device snapshot`" + ` does: text
even when piped, unless you pass --json. It saves a second command after every action. There is
no need to wait first: a snapshot waits for the screen to settle on Android.

JSON: {"status":"ok"}, except where a command says otherwise. With --snapshot:
{"status":"ok","snapshot":{"elements":[...]}}`,
		Example: `  mobilenext device io tap @e5
  mobilenext device io tap @e5 --snapshot
  mobilenext device io fill "dev@example.com"
  mobilenext device io swipe 500,1500,500,500`,
	}
	addCommands(cmd,
		newTapCmd(env, "tap", "Tap once", (*api.Control).Tap),
		newTapCmd(env, "doubletap", "Tap twice quickly", (*api.Control).DoubleTap),
		newLongPressCmd(env), newSwipeCmd(env), newDragCmd(env), newPinchCmd(env),
		newButtonCmd(env), newKeysCmd(env),
		newTextCmd(env, "text", "Type text into the focused field", `  mobilenext device io text "hello"`, (*api.Control).TypeText),
		newTextCmd(env, "fill", `Replace the focused field's text in one step; "" clears it`,
			`  mobilenext device io fill "dev@example.com"`, (*api.Control).FillText),
		newKeyboardCmd(env), newClipboardCmd(env),
	)
	deviceFlag(env, cmd)
	return cmd
}

// target is a place on the screen: a point, or a ref to look up.
type target struct {
	point api.Point
	ref   string
}

// parseTargets reads places joined by commas, such as "10,20", "@e5" or "@e1,300,400".
func parseTargets(text string, want int) ([]target, error) {
	var targets []target
	parts := strings.Split(text, ",")
	for i := 0; i < len(parts); i++ {
		part := strings.TrimSpace(parts[i])
		if strings.HasPrefix(part, "@") {
			targets = append(targets, target{ref: part})
			continue
		}
		// Coordinates take this part and the next.
		i++
		if i == len(parts) {
			return nil, badTarget(text, want)
		}
		x, errX := strconv.Atoi(part)
		y, errY := strconv.Atoi(strings.TrimSpace(parts[i]))
		if errX != nil || errY != nil || x < 0 || y < 0 {
			return nil, badTarget(text, want)
		}
		targets = append(targets, target{point: api.Point{X: x, Y: y}})
	}
	if len(targets) != want {
		return nil, badTarget(text, want)
	}
	return targets, nil
}

func badTarget(text string, want int) error {
	if want == 1 {
		return usagef("%q is not a place on the screen; use x,y or a ref such as @e5", text)
	}
	return usagef("%q is not a start and an end; use x1,y1,x2,y2 or refs such as @e1,@e2", text)
}

// resolve turns targets into points. Refs are looked up together, on one view of the screen.
func resolve(ctx context.Context, control *api.Control, targets []target) ([]api.Point, error) {
	points := make([]api.Point, len(targets))
	var elements []api.Element
	for i, place := range targets {
		if place.ref == "" {
			points[i] = place.point
			continue
		}
		if elements == nil {
			var err error
			if elements, err = control.Elements(ctx); err != nil {
				return nil, fmt.Errorf("look up %s: %w", place.ref, err)
			}
		}
		element := findRef(elements, place.ref)
		if element == nil {
			return nil, fmt.Errorf("%w: %s", errStaleRef, place.ref)
		}
		points[i] = element.Rect.Center()
	}
	return points, nil
}

func findRef(elements []api.Element, ref string) *api.Element {
	for i := range elements {
		if elements[i].Ref == ref {
			return &elements[i]
		}
		if found := findRef(elements[i].Children, ref); found != nil {
			return found
		}
	}
	return nil
}

// touch runs a gesture on the places named by text, and returns the device it ran on.
func (e *runtimeEnv) touch(
	ctx context.Context, text string, want int, gesture func(*api.Control, []api.Point) error,
) (*api.Control, []api.Point, error) {
	targets, err := parseTargets(text, want)
	if err != nil {
		return nil, nil, err
	}
	control, err := e.control(ctx)
	if err != nil {
		return nil, nil, err
	}
	points, err := resolve(ctx, control, targets)
	if err != nil {
		return nil, nil, err
	}
	return control, points, gesture(control, points)
}

// snapshotFlag adds --snapshot to a command whose action can change the screen.
func snapshotFlag(cmd *cobra.Command, snapshot *bool) {
	cmd.Flags().BoolVar(snapshot, "snapshot", false, "then print the screen, as mobilenext device snapshot does")
}

// printDoneAndScreen prints message, and with snapshot also the screen after the action.
func (e *runtimeEnv) printDoneAndScreen(ctx context.Context, control *api.Control, message string, snapshot bool) error {
	if !snapshot {
		return e.printDone(message)
	}
	// The action is done whatever the snapshot does. The hint says so, because the message of an
	// error from the server is its own, and repeating a tap could do it twice.
	failed := func(err error) error {
		done := strings.TrimSuffix(message, ".")
		return withHint(fmt.Errorf("%s, but the snapshot failed: %w", done, err),
			done+" before the snapshot failed, so do not repeat it; run `mobilenext device snapshot` to see the screen")
	}
	if e.askedForJSON() {
		screen, err := control.Snapshot(ctx, false)
		if err != nil {
			return failed(err)
		}
		return e.print(struct {
			Status   string        `json:"status"`
			Snapshot *api.Snapshot `json:"snapshot"`
		}{"ok", screen}, nil)
	}
	text, err := control.SnapshotText(ctx, false)
	if err != nil {
		return failed(err)
	}
	return e.printText(message + "\n\n" + strings.TrimRight(text, "\n"))
}

func pointLabel(point api.Point) string {
	return fmt.Sprintf("%d,%d", point.X, point.Y)
}

func newTapCmd(
	env *runtimeEnv, name, short string, tap func(*api.Control, context.Context, api.Point) error,
) *cobra.Command {
	snapshot := false
	cmd := &cobra.Command{
		Use:     name + " <x,y | @ref>",
		Short:   short,
		Example: "  mobilenext device io " + name + " @e5\n  mobilenext device io " + name + " 100,200 --snapshot",
		Args:    exactArgs("x,y | @ref"),
		RunE: func(cmd *cobra.Command, args []string) error {
			control, points, err := env.touch(cmd.Context(), args[0], 1, func(control *api.Control, at []api.Point) error {
				return tap(control, cmd.Context(), at[0])
			})
			if err != nil {
				return err
			}
			return env.printDoneAndScreen(cmd.Context(), control, "Tapped "+pointLabel(points[0])+".", snapshot)
		},
	}
	snapshotFlag(cmd, &snapshot)
	return cmd
}

func newLongPressCmd(env *runtimeEnv) *cobra.Command {
	var duration time.Duration
	snapshot := false
	cmd := &cobra.Command{
		Use:     "longpress <x,y | @ref>",
		Short:   "Hold a finger down",
		Example: `  mobilenext device io longpress @e5 --duration 2s`,
		Args:    exactArgs("x,y | @ref"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkGesture(duration); err != nil {
				return err
			}
			control, points, err := env.touch(cmd.Context(), args[0], 1, func(control *api.Control, at []api.Point) error {
				return control.LongPress(cmd.Context(), at[0], duration.Milliseconds())
			})
			if err != nil {
				return err
			}
			return env.printDoneAndScreen(cmd.Context(), control, "Pressed "+pointLabel(points[0])+".", snapshot)
		},
	}
	cmd.Flags().DurationVar(&duration, "duration", defaultLongPress, "how long to hold")
	snapshotFlag(cmd, &snapshot)
	return cmd
}

func checkGesture(durations ...time.Duration) error {
	var total time.Duration
	for _, duration := range durations {
		if duration < 0 {
			return usagef("a duration cannot be negative")
		}
		// Checked one by one, so that the sum cannot overflow.
		if total += min(duration, maxGesture+1); total > maxGesture {
			return usagef("a gesture can take at most %s", maxGesture)
		}
	}
	return nil
}

func newSwipeCmd(env *runtimeEnv) *cobra.Command {
	var duration time.Duration
	snapshot := false
	cmd := &cobra.Command{
		Use:     "swipe <x1,y1,x2,y2>",
		Short:   "Swipe from one point to another",
		Example: `  mobilenext device io swipe 500,1500,500,500`,
		Args:    exactArgs("x1,y1,x2,y2"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkGesture(duration); err != nil {
				return err
			}
			control, points, err := env.touch(cmd.Context(), args[0], startAndEnd, func(control *api.Control, at []api.Point) error {
				return control.Swipe(cmd.Context(), at[0], at[1], duration.Milliseconds())
			})
			if err != nil {
				return err
			}
			return env.printDoneAndScreen(cmd.Context(), control,
				"Swiped "+pointLabel(points[0])+" to "+pointLabel(points[1])+".", snapshot)
		},
	}
	cmd.Flags().DurationVar(&duration, "duration", 0, "how long it takes (default: the platform's)")
	snapshotFlag(cmd, &snapshot)
	return cmd
}

func newDragCmd(env *runtimeEnv) *cobra.Command {
	var duration, hold time.Duration
	snapshot := false
	cmd := &cobra.Command{
		Use:   "drag <from,to>",
		Short: "Drag something from one place to another",
		Long: `Drag something from one place to another. Each end is x,y or a ref.

--hold keeps the finger still first, which is how most apps tell a drag from a scroll.`,
		Example: `  mobilenext device io drag @e1,@e2 --hold 500ms
  mobilenext device io drag @e1,300,400`,
		Args: exactArgs("from,to"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkGesture(duration, hold); err != nil {
				return err
			}
			control, points, err := env.touch(cmd.Context(), args[0], startAndEnd, func(control *api.Control, at []api.Point) error {
				return control.Drag(cmd.Context(), at[0], at[1], hold.Milliseconds(), duration.Milliseconds())
			})
			if err != nil {
				return err
			}
			return env.printDoneAndScreen(cmd.Context(), control,
				"Dragged "+pointLabel(points[0])+" to "+pointLabel(points[1])+".", snapshot)
		},
	}
	cmd.Flags().DurationVar(&duration, "duration", defaultDrag, "how long the finger travels")
	cmd.Flags().DurationVar(&hold, "hold", 0, "how long to hold before moving")
	snapshotFlag(cmd, &snapshot)
	return cmd
}

func newPinchCmd(env *runtimeEnv) *cobra.Command {
	at, distance, duration := "", 0, time.Duration(0)
	snapshot := false
	cmd := &cobra.Command{
		Use:     "pinch <in|out>",
		Short:   "Pinch out to zoom in, or in to zoom out",
		Example: `  mobilenext device io pinch out --at 500,800`,
		Args:    exactArgs("in|out"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != "in" && args[0] != "out" {
				return usagef("pinch takes in or out, not %q", args[0])
			}
			if err := checkGesture(duration); err != nil {
				return err
			}
			if distance < 0 {
				return usagef("--distance cannot be negative")
			}
			pinch := func(control *api.Control, center *api.Point) error {
				return control.Pinch(cmd.Context(), center, args[0], distance, duration.Milliseconds())
			}
			if at != "" {
				control, _, err := env.touch(cmd.Context(), at, 1, func(control *api.Control, center []api.Point) error {
					return pinch(control, &center[0])
				})
				if err != nil {
					return err
				}
				return env.printDoneAndScreen(cmd.Context(), control, "Pinched "+args[0]+".", snapshot)
			}
			return env.actAndShow(cmd.Context(), "Pinched "+args[0]+".", snapshot, func(control *api.Control) error {
				return pinch(control, nil)
			})
		},
	}
	snapshotFlag(cmd, &snapshot)
	cmd.Flags().StringVar(&at, "at", "", "center of the pinch, `x,y or @ref` (default: the middle of the screen)")
	cmd.Flags().IntVar(&distance, "distance", 0, "how far each finger travels (default: scaled to the screen)")
	cmd.Flags().DurationVar(&duration, "duration", defaultPinch, "how long it takes")
	return cmd
}

// act runs one action on the chosen device and prints message.
func (e *runtimeEnv) act(ctx context.Context, message string, action func(*api.Control) error) error {
	return e.actAndShow(ctx, message, false, action)
}

// actAndShow is act, and with snapshot it also prints the screen after the action.
func (e *runtimeEnv) actAndShow(ctx context.Context, message string, snapshot bool, action func(*api.Control) error) error {
	control, err := e.control(ctx)
	if err != nil {
		return err
	}
	if err := action(control); err != nil {
		return err
	}
	return e.printDoneAndScreen(ctx, control, message, snapshot)
}

func newButtonCmd(env *runtimeEnv) *cobra.Command {
	snapshot := false
	cmd := &cobra.Command{
		Use:   "button <name>",
		Short: "Press a hardware button",
		Long: `Press a hardware button. Names ignore case.

Both:    HOME, POWER, LOCK, VOLUME_UP, VOLUME_DOWN, ENTER
Android: BACK, APP_SWITCH, BACKSPACE, DPAD_UP, DPAD_DOWN, DPAD_LEFT, DPAD_RIGHT, DPAD_CENTER`,
		Example: `  mobilenext device io button home`,
		Args:    exactArgs("name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			button := strings.ToUpper(args[0])
			return env.actAndShow(cmd.Context(), "Pressed "+button+".", snapshot, func(control *api.Control) error {
				return control.PressButton(cmd.Context(), button)
			})
		},
	}
	snapshotFlag(cmd, &snapshot)
	return cmd
}

func newKeysCmd(env *runtimeEnv) *cobra.Command {
	snapshot := false
	cmd := &cobra.Command{
		Use:   "keys <combo>...",
		Short: "Press keyboard keys, with modifiers",
		Long: `Press keyboard keys, in order. A combo is a key with optional modifiers.

Keys are the physical keys and ignore case: cmd+A is cmd+a. Use shift+a to hold shift.`,
		Example: `  mobilenext device io keys cmd+a backspace`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return exactArgs("combo")(cmd, args)
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.actAndShow(cmd.Context(), "Pressed "+strings.Join(args, " ")+".", snapshot, func(control *api.Control) error {
				return control.PressKeys(cmd.Context(), args)
			})
		},
	}
	snapshotFlag(cmd, &snapshot)
	return cmd
}

func newTextCmd(
	env *runtimeEnv, name, short, example string, enter func(*api.Control, context.Context, string) error,
) *cobra.Command {
	snapshot := false
	cmd := &cobra.Command{
		Use:     name + " <text>",
		Short:   short,
		Long:    short + ".\n\nTap the field first to focus it. Put -- before text that starts with a dash.",
		Example: example,
		Args:    exactArgs("text"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return env.actAndShow(cmd.Context(), "Entered the text.", snapshot, func(control *api.Control) error {
				return enter(control, cmd.Context(), args[0])
			})
		},
	}
	snapshotFlag(cmd, &snapshot)
	return cmd
}

func newKeyboardCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{Use: "keyboard", Short: "Check or hide the on-screen keyboard"}
	addCommands(cmd,
		newKeyboardSubCmd(env, "status", "Check whether the keyboard is showing", "visible", (*api.Control).KeyboardVisible,
			"The keyboard is showing.", "The keyboard is hidden."),
		newKeyboardSubCmd(env, "hide", "Hide the keyboard (on iOS, only in debuggable apps)", "dismissed", (*api.Control).HideKeyboard,
			"Hid the keyboard.", "There was no keyboard to hide."),
	)
	return cmd
}

func newKeyboardSubCmd(
	env *runtimeEnv, name, short, field string, ask func(*api.Control, context.Context) (bool, error), yes, no string,
) *cobra.Command {
	return &cobra.Command{
		Use:   name,
		Short: short,
		Long:  short + ".\n\nJSON: {\"" + field + "\"}",
		Args:  exactArgs(),
		RunE: func(cmd *cobra.Command, _ []string) error {
			control, err := env.control(cmd.Context())
			if err != nil {
				return err
			}
			answer, err := ask(control, cmd.Context())
			if err != nil {
				return err
			}
			message := no
			if answer {
				message = yes
			}
			return env.print(map[string]bool{field: answer}, [][]string{{message}})
		},
	}
}

func newClipboardCmd(env *runtimeEnv) *cobra.Command {
	cmd := &cobra.Command{Use: "clipboard", Short: "Read or replace the device's clipboard"}
	addCommands(cmd,
		&cobra.Command{
			Use:   "get",
			Short: "Print the clipboard's text",
			Long:  "Print the clipboard's text.\n\nJSON: {\"text\"}",
			Args:  exactArgs(),
			RunE: func(cmd *cobra.Command, _ []string) error {
				control, err := env.control(cmd.Context())
				if err != nil {
					return err
				}
				text, err := control.Clipboard(cmd.Context())
				if err != nil {
					return err
				}
				if env.wantsJSON() {
					return env.print(map[string]string{"text": text}, nil)
				}
				return env.printText(text)
			},
		},
		&cobra.Command{
			Use:   "set <text>",
			Short: "Replace the clipboard's text",
			Args:  exactArgs("text"),
			RunE: func(cmd *cobra.Command, args []string) error {
				return env.act(cmd.Context(), "Set the clipboard.", func(control *api.Control) error {
					return control.SetClipboard(cmd.Context(), args[0])
				})
			},
		},
	)
	return cmd
}
