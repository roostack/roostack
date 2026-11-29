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

// SetRecipient turns the lab's email through Cloud on or off for one of
// its people (SPEC.md §6.13), their own choice from their account, then
// checks in so the pages show how it stands. It returns how the address
// stands at Cloud now (on, for an address that never confirmed: waiting
// for its answer to Cloud's question). Cloud's refusal is an *Error with
// its Code (cloudapi.RecipientNever, RecipientUnknown).
func (s *Service) SetRecipient(ctx context.Context, email string, on bool) (cloudapi.RecipientStatus, error) {
	s.mu.Lock()
	linked := s.st.Linked
	s.mu.Unlock()
	if !linked {
		return cloudapi.RecipientStatus{}, ErrNotLinked
	}
	var st cloudapi.RecipientStatus
	if err := s.client.do(ctx, true, http.MethodPut, cloudapi.PathLabRecipient, cloudapi.RecipientChoice{Email: email, On: on}, &st); err != nil {
		return st, err
	}
	return st, s.Check(ctx)
}
