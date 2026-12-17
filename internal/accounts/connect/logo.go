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

// apiLogo serves one stored logo. It is the one read here that needs no
// session: an approval link opens without one and shows the logo beside the
// From address. The logo's random id is the key to it, a new one per upload,
// and it is written only where the owner or the holder of an approval link
// reads it.
//
// It stays no-store like the rest of these routes: an open approval keeps the
// id of a logo that was since replaced or deleted, and a cached copy would
// still appear beside the address.
func (s *Server) apiLogo(w http.ResponseWriter, r *http.Request) {
	owner := s.d.Owner
	if owner == "" {
		var ok bool
		if owner, ok = s.apiOwner(w, r); !ok {
			return
		}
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
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(png)
}
