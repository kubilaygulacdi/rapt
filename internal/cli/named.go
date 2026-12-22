package cli

import (
	"cmp"
	"strings"

	"github.com/kubilaygulacdi/rapt/internal/flow"
)

// wantNamed is what a command that takes a thread wants: a document of it by
// its number, or its id.
const wantNamed = "a document by its number, like emma 7"

// named is the document or thread args name, as flow.Flow.Find takes it:
// "emma 7" as its words come, a display name of several too (Emma Kaya 7),
// or one argument ("emma 7", emma#7, or a thread's id). ok is false if they
// have neither form.
func named(args []string) (s string, ok bool) {
	s = strings.Join(args, " ")
	return s, flow.IsRef(s)
}

// refOf is how a command names m, a message of the hub: by its number,
// "emma 7", or with none by its thread's id.
func refOf(n *flow.Numbers, m flow.Msg) string {
	return cmp.Or(n.Ref(n.Of(m.Path)), m.Msg.Thread)
}
