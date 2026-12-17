package connect

import (
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/change-fabric/moose/internal/accounts/logo"
	"github.com/change-fabric/moose/internal/accounts/store"
)

// apiSetLogo stores the request body, the bytes of one picture, as the
// account's logo. What is kept is what logo.Normalize draws from it.
func (s *Server) apiSetLogo(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiMutation(w, r)
	if !ok {
		return
	}
	a, ok := s.apiAccountFor(w, r, owner)
	if !ok {
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, logo.MaxUpload))
	if tooBig := (*http.MaxBytesError)(nil); errors.As(err, &tooBig) {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "logo_too_large",
			fmt.Sprintf("That file is over %d MB. Choose a smaller one.", logo.MaxUpload>>20), nil)
		return
	}
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "bad_request", "The file did not arrive complete. Try again.", nil)
		return
	}
	png, err := logo.Normalize(raw)
	switch {
	case errors.Is(err, logo.ErrType):
		writeAPIError(w, http.StatusUnsupportedMediaType, "logo_type", "Choose a PNG, JPEG or WebP image.", nil)
		return
	case errors.Is(err, logo.ErrDimensions):
		writeAPIError(w, http.StatusUnprocessableEntity, "logo_dimensions",
			fmt.Sprintf("That image is over %d pixels wide or tall. Choose a smaller one.", logo.MaxSide), nil)
		return
	case errors.Is(err, logo.ErrBlank):
		writeAPIError(w, http.StatusUnprocessableEntity, "logo_blank", "That image is fully transparent. Choose another one.", nil)
		return
	case errors.Is(err, logo.ErrUnreadable):
		writeAPIError(w, http.StatusUnprocessableEntity, "logo_unreadable", "That image could not be read. Save it again as a PNG and retry.", nil)
		return
	case err != nil:
		s.apiOpFail(w, internalErr("encode logo", err))
		return
	}
	s.saveLogo(w, r, owner, a, png)
}

func (s *Server) apiRemoveLogo(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiMutation(w, r)
	if !ok {
		return
	}
	a, ok := s.apiAccountFor(w, r, owner)
	if !ok {
		return
	}
	s.saveLogo(w, r, owner, a, nil)
}

func (s *Server) saveLogo(w http.ResponseWriter, r *http.Request, owner string, a store.Account, png []byte) {
	err := s.d.Store.SetAccountLogo(r.Context(), owner, a.ID, png)
	if errors.Is(err, store.ErrInvalidTransition) {
		writeAPIError(w, http.StatusConflict, "account_disconnected", a.Address+" is disconnected. Connect it again before adding a logo.", nil)
		return
	}
	if err != nil {
		s.apiOpFail(w, internalErr("set logo", err))
		return
	}
	s.apiUpdated(w, r, owner, a.ID)
}

// apiLogo serves one stored logo to its signed-in owner. The id in the path
// changes with every upload, so the browser may keep the picture; signing out
// clears it (Clear-Site-Data).
func (s *Server) apiLogo(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.apiOwner(w, r)
	if !ok {
		return
	}
	png, err := s.d.Store.AccountLogo(r.Context(), owner, r.PathValue("id"), r.PathValue("logo"))
	if errors.Is(err, store.ErrNotFound) {
		writeAPIError(w, http.StatusNotFound, "not_found", "That account has no such logo.", nil)
		return
	}
	if err != nil {
		s.apiOpFail(w, internalErr("get logo", err))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(png)
}
