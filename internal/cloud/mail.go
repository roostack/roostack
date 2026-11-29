package cloud

import (
	"context"
	"errors"
	"net/http"

	"roostack.cloud/roostack/cloudapi"
)

// ErrNotLinked is a request that needs the link while the lab isn't
// linked to Roostack Cloud.
var ErrNotLinked = errors.New("this lab isn't linked to Roostack Cloud")

// SendMail sends one of the lab's emails through Roostack Cloud (SPEC.md
// §6.13), which delivers it only to one of the lab's people who has
// confirmed they want its email. Cloud's refusal is an *Error with its
// Code (cloudapi.MailNotConfirmed, MailLimit), and a Cloud that doesn't
// send labs' email answers 404.
func (s *Service) SendMail(ctx context.Context, m cloudapi.LabMail) error {
	s.mu.Lock()
	linked := s.st.Linked
	s.mu.Unlock()
	if !linked {
		return ErrNotLinked
	}
	return s.client.do(ctx, true, http.MethodPost, cloudapi.PathLabMail, m, nil)
}
