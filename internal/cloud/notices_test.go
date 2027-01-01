package cloud

// TakeNotices gives what has not been told and marks it told.
func (w *WaitingList) TakeNotices() ([]Notice, error) {
	out, err := w.Untold()
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(out))
	for i, n := range out {
		ids[i] = n.ID
	}
	return out, w.MarkTold(ids)
}
