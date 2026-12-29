package controllers

import (
	"flickmate-go/internal/services"
	"net/http"
)

func (a *API) Recommend(r *http.Request, _ ID) (any, error) {
	var p services.Preferences
	if decode(r, &p) != nil {
		return nil, bad
	}
	return a.Catalog.Recommend(r.Context(), p)
}
