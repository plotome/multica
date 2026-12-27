package agentquestion

import "github.com/multica-ai/multica/server/pkg/redact"

// RedactChatQuestion masks agent prose before deriving any transcript,
// preview or answer. Reject credential-shaped identifiers instead of
// changing them, since an answer references each option by its exact ID.
func RedactChatQuestion(p *Payload) bool {
	rewritePayloadStruct(p, func(s string, _ int) string { return redact.Prose(s) })
	for _, q := range p.Questions {
		if redact.Prose(q.ID) != q.ID {
			return false
		}
		for _, o := range q.Options {
			if redact.Prose(o.ID) != o.ID {
				return false
			}
		}
	}
	return true
}
