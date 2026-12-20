package routerstore

// Client-side dispatchable filter over rows ListTasks already returned.
//
// Siblings (the same rule, three other spellings; change them together):
//   - TaskEligibility.Dispatchable (taskeligibility.go): one row, one store call
//   - dispatchableTaskPredicate / claimableTaskPredicate (runnable.go): the SQL
//     behind RunnableFor.DispatchableLedgerTasks, claim and the wake loop
//
// Task deliberately exposes neither the lease token (a capability) nor
// claimed_by/thread_id/attempts, so no listed field proves "no lease recorded"
// or "attempts < MaxRetriesPerItem". The rows can only be ruled OUT locally;
// DispatchableTasks settles the survivors with the lane's dispatchable COUNT
// (one call) and asks TaskEligibility only when that count cannot decide.

// taskMayDispatch is the part of the dispatchable rule readable from a listed
// row: status, dependency (same agent, done) and responsible party. false is
// definitive; true means only "not ruled out".
func taskMayDispatch(t Task, byID map[string]Task) bool {
	if t.Status != "pending" && t.Status != "in-progress" {
		return false
	}
	if t.ResponsibleParty != "" && t.ResponsibleParty != "self" && t.ResponsibleParty != t.Agent {
		return false
	}
	if t.BlockedBy == "" {
		return true
	}
	dep, ok := byID[t.BlockedBy]
	return ok && dep.Status == "done"
}

// DispatchableTasks returns the rows of agent in all (the FULL list, terminal
// rows included, so a done dependency is found) that TaskEligibility would call
// Dispatchable, in order. count returns the lane's dispatchable total
// (RunnableFor); eligible is the per-row fallback. Survivors S of taskMayDispatch
// always contain the dispatchable set D, so |D| == 0 means none and |D| == |S|
// means all; otherwise eligible runs only until the remaining rows are decided.
func DispatchableTasks(all []Task, agent string, count func() (int, error), eligible func(taskID string) (bool, error)) ([]Task, error) {
	byID := make(map[string]Task, len(all))
	for _, t := range all {
		if t.Agent == agent {
			byID[t.TaskID] = t
		}
	}
	cand := []Task{}
	for _, t := range all {
		if t.Agent == agent && taskMayDispatch(t, byID) {
			cand = append(cand, t)
		}
	}
	if len(cand) == 0 {
		return cand, nil
	}
	need, err := count()
	if err != nil {
		return nil, err
	}
	if need == 0 {
		return []Task{}, nil
	}
	if need == len(cand) {
		return cand, nil
	}
	out := []Task{}
	for i, t := range cand {
		if need == 0 {
			break
		}
		if need == len(cand)-i { // every remaining row must be dispatchable
			out = append(out, cand[i:]...)
			break
		}
		ok, err := eligible(t.TaskID)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, t)
			need--
		}
	}
	return out, nil
}
