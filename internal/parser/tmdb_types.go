package parser

// ShowInfo represents a TV show search result from TMDB
type ShowInfo struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	GenreIDs     []int  `json:"genre_ids"`
	FirstAirDate string `json:"first_air_date"`
}

// SeasonTMDB represents a TV show season
type SeasonTMDB struct {
	AirDate      string `json:"air_date"`
	EpisodeCount int    `json:"episode_count"`
	PosterPath   string `json:"poster_path"`
	SeasonNumber int    `json:"season_number"`
}

// TVShow represents detailed TV show information from TMDB
type TVShow struct {
	ID           int          `json:"id"`
	Name         string       `json:"name"`
	OriginalName string       `json:"original_name"`
	PosterPath   string       `json:"poster_path"`
	Status       string       `json:"status"`
	InProduction bool         `json:"in_production"`
	Seasons      []SeasonTMDB `json:"seasons"`
	VoteAverage  float64      `json:"vote_average"`
}

// SearchResult represents the search result from TMDB API
type SearchResult struct {
	Results []ShowInfo `json:"results"`
}
