package routes

import (
	"github.com/denelop/potok/pkg/streaming"
	"github.com/gorilla/mux"
)

func API(router *mux.Router) {
	router.HandleFunc(
		streaming.HTTP_PATH,
		streaming.Handler,
	).Methods("GET")
	// films, daily snapshots and index.json for streams with a timelapse, 404 for every other stream
	router.HandleFunc(
		streaming.TIMELAPSE_HTTP_PATH,
		streaming.TimelapseHandler,
	).Methods("GET")
}
