package routes

import (
	"github.com/denelop/potok/pkg/streaming"
	"github.com/gorilla/mux"
)

func API(router *mux.Router) {
	// dvr playlist and segments for streams with a dvr, registered first because mux takes the
	// first matching route and dvr.m3u8 also matches the generic stream file route
	router.HandleFunc(
		streaming.DVR_PLAYLIST_HTTP_PATH,
		streaming.DVRHandler,
	).Methods("GET")
	router.HandleFunc(
		streaming.DVR_SEGMENT_HTTP_PATH,
		streaming.DVRHandler,
	).Methods("GET")
	router.HandleFunc(
		streaming.HTTP_PATH,
		streaming.Handler,
	).Methods("GET")
	// films, daily snapshots and index.json for streams with a timelapse, 404 for every other stream
	router.HandleFunc(
		streaming.TIMELAPSE_HTTP_PATH,
		streaming.TimelapseHandler,
	).Methods("GET")
	// html, json and yaml stats, all behind ?token= and a 404 without it
	for _, statsPath := range []string{"/stats", "/stats.html", "/stats.json", "/stats.yaml", "/stats.yml"} {
		router.HandleFunc(statsPath, streaming.StatsHandler).Methods("GET")
	}
}
