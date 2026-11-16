package term

// Foreground is nil on Windows, which has no foreground process group: the
// system can't tell what runs in the pane.
// TODO(windows-security): walk the pane's process tree, so a claude started
// without rapt's rules is marked.
func (s *Session) Foreground() []Proc {
	return nil
}
