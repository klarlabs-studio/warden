package domain

// HeldStep is a step the config calls light that waits for the queue anyway.
type HeldStep struct {
	Step StepName
	Why  string
}

// SlotSplit divides the steps into those that run before the gate queue and
// those that wait for it, each in declared order.
//
// A step goes first only when running it early judges what running it in its
// place would judge. So a step that can change files never does, and nothing
// does after a step that waits and changes files. rebase is warden's own and
// quick: it may go first, but never ahead of a step listed before it.
func (p ResolvedPolicy) SlotSplit() (first, rest []StepName, held []HeldStep) {
	var writer StepName // the last step so far that waits and changes files
	for _, s := range p.Steps {
		why := ""
		switch {
		case !p.LightSteps[s]:
		case s != StepRebase && p.WritesTree(s):
			why = "it can change files"
		case writer != "":
			why = "it comes after " + string(writer) + ", which changes files and waits"
		case s == StepRebase && len(rest) > 0:
			why = "it is listed after " + string(rest[0]) + ", which waits"
		default:
			first = append(first, s)
			continue
		}
		if why != "" {
			held = append(held, HeldStep{Step: s, Why: why})
		}
		rest = append(rest, s)
		if p.KeepsWrites(s) {
			writer = s
		}
	}
	return first, rest, held
}
