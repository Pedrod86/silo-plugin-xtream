package xtream

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Category is a live, movie or series category.
type Category struct {
	ID       Str `json:"category_id"`
	Name     Str `json:"category_name"`
	ParentID Int `json:"parent_id"`
}

// LiveStream is one channel from get_live_streams.
type LiveStream struct {
	Num          Int `json:"num"`
	Name         Str `json:"name"`
	StreamID     Int `json:"stream_id"`
	Icon         Str `json:"stream_icon"`
	EPGChannelID Str `json:"epg_channel_id"`
	CategoryID   Str `json:"category_id"`
	TVArchive    Int `json:"tv_archive"`
	ArchiveDays  Int `json:"tv_archive_duration"`
	Added        Str `json:"added"`
}

// VodStream is one movie from get_vod_streams.
type VodStream struct {
	Num        Int `json:"num"`
	Name       Str `json:"name"`
	StreamID   Int `json:"stream_id"`
	Icon       Str `json:"stream_icon"`
	Rating     Str `json:"rating"`
	CategoryID Str `json:"category_id"`
	Container  Str `json:"container_extension"`
	Added      Str `json:"added"`
}

// Series is one show from get_series.
type Series struct {
	Num          Int `json:"num"`
	Name         Str `json:"name"`
	SeriesID     Int `json:"series_id"`
	Cover        Str `json:"cover"`
	Plot         Str `json:"plot"`
	Genre        Str `json:"genre"`
	ReleaseDate  Str `json:"releaseDate"`
	ReleaseDate2 Str `json:"release_date"`
	Rating       Str `json:"rating"`
	CategoryID   Str `json:"category_id"`
	LastModified Str `json:"last_modified"`
}

// Year returns the release year when the panel gives one.
func (s Series) Year() string {
	d := string(s.ReleaseDate)
	if d == "" {
		d = string(s.ReleaseDate2)
	}
	if len(d) >= 4 {
		if _, err := strconv.Atoi(d[:4]); err == nil {
			return d[:4]
		}
	}
	return ""
}

// UserInfo is the user_info block of the login response.
type UserInfo struct {
	Username       Str  `json:"username"`
	Auth           Int  `json:"auth"`
	Status         Str  `json:"status"`
	ExpDate        Str  `json:"exp_date"`
	IsTrial        Str  `json:"is_trial"`
	ActiveCons     Int  `json:"active_cons"`
	MaxConnections Int  `json:"max_connections"`
	CreatedAt      Str  `json:"created_at"`
	Formats        Strs `json:"allowed_output_formats"`
	Message        Str  `json:"message"`
}

// ServerInfo is the server_info block of the login response.
type ServerInfo struct {
	URL          Str `json:"url"`
	Port         Str `json:"port"`
	HTTPSPort    Str `json:"https_port"`
	Protocol     Str `json:"server_protocol"`
	Timezone     Str `json:"timezone"`
	TimestampNow Int `json:"timestamp_now"`
}

type loginResponse struct {
	UserInfo   UserInfo   `json:"user_info"`
	ServerInfo ServerInfo `json:"server_info"`
}

// Account is what the page shows about the subscription. It never carries
// the password.
type Account struct {
	Username       string   `json:"username"`
	Status         string   `json:"status"`
	Expires        int64    `json:"expires"` // unix seconds, 0 = never / unknown
	Trial          bool     `json:"trial"`
	ActiveCons     int64    `json:"active_connections"`
	MaxConnections int64    `json:"max_connections"`
	Formats        []string `json:"formats"`
	Timezone       string   `json:"timezone"`
	Message        string   `json:"message,omitempty"`
}

// HLS reports whether the panel lets this account use .m3u8 output. Panels
// that leave the list empty usually allow everything.
func (a Account) HLS() bool {
	if len(a.Formats) == 0 {
		return true
	}
	for _, f := range a.Formats {
		if strings.EqualFold(f, "m3u8") || strings.EqualFold(f, "hls") {
			return true
		}
	}
	return false
}

// Episode is one episode from get_series_info.
type Episode struct {
	ID        Str             `json:"id"`
	Num       Int             `json:"episode_num"`
	Title     Str             `json:"title"`
	Container Str             `json:"container_extension"`
	Season    Int             `json:"season"`
	RawInfo   json.RawMessage `json:"info"`
	Added     Str             `json:"added"`
}

type episodeInfo struct {
	Plot     Str `json:"plot"`
	Duration Str `json:"duration"`
	Secs     Int `json:"duration_secs"`
	Image    Str `json:"movie_image"`
	Rating   Str `json:"rating"`
	Air      Str `json:"releasedate"`
	Air2     Str `json:"air_date"`
}

// EpisodeOut is an episode as the page sees it.
type EpisodeOut struct {
	ID        string `json:"id"`
	Num       int64  `json:"num"`
	Season    int64  `json:"season"`
	Title     string `json:"title"`
	Container string `json:"ext"`
	Plot      string `json:"plot,omitempty"`
	Duration  string `json:"duration,omitempty"`
	Image     string `json:"image,omitempty"`
	Air       string `json:"air,omitempty"`
}

// SeasonOut groups a season's episodes.
type SeasonOut struct {
	Season   int64        `json:"season"`
	Name     string       `json:"name"`
	Episodes []EpisodeOut `json:"episodes"`
}

// SeriesInfo is a show's details and episodes.
type SeriesInfo struct {
	Name     string      `json:"name"`
	Plot     string      `json:"plot,omitempty"`
	Cast     string      `json:"cast,omitempty"`
	Director string      `json:"director,omitempty"`
	Genre    string      `json:"genre,omitempty"`
	Year     string      `json:"year,omitempty"`
	Rating   string      `json:"rating,omitempty"`
	Cover    string      `json:"cover,omitempty"`
	Backdrop string      `json:"backdrop,omitempty"`
	Trailer  string      `json:"trailer,omitempty"`
	Seasons  []SeasonOut `json:"seasons"`
}

type seriesInfoResponse struct {
	Info     json.RawMessage `json:"info"`
	Seasons  json.RawMessage `json:"seasons"`
	Episodes json.RawMessage `json:"episodes"`
}

type mediaInfo struct {
	Name        Str             `json:"name"`
	Title       Str             `json:"title"`
	Plot        Str             `json:"plot"`
	Description Str             `json:"description"`
	Cast        Str             `json:"cast"`
	Actors      Str             `json:"actors"`
	Director    Str             `json:"director"`
	Genre       Str             `json:"genre"`
	ReleaseDate Str             `json:"releaseDate"`
	Release2    Str             `json:"releasedate"`
	Rating      Str             `json:"rating"`
	Cover       Str             `json:"cover"`
	MovieImage  Str             `json:"movie_image"`
	CoverBig    Str             `json:"cover_big"`
	Backdrop    json.RawMessage `json:"backdrop_path"`
	Trailer     Str             `json:"youtube_trailer"`
	Duration    Str             `json:"duration"`
}

func (m mediaInfo) year() string {
	for _, d := range []Str{m.ReleaseDate, m.Release2} {
		if len(d) >= 4 {
			if _, err := strconv.Atoi(string(d[:4])); err == nil {
				return string(d[:4])
			}
		}
	}
	return ""
}

func (m mediaInfo) backdrop() string {
	var list Strs
	_ = json.Unmarshal(m.Backdrop, &list)
	if len(list) > 0 {
		return list[0]
	}
	return ""
}

func firstNonEmpty(v ...Str) string {
	for _, s := range v {
		if s != "" {
			return string(s)
		}
	}
	return ""
}

// parseSeriesInfo turns get_series_info into seasons of episodes. Panels
// return episodes as {"1":[...],"2":[...]}, as a list of lists, or as a flat
// list, and info as an object or an empty list.
func parseSeriesInfo(body []byte, fallbackName string) (SeriesInfo, error) {
	var r seriesInfoResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return SeriesInfo{}, err
	}
	var mi mediaInfo
	if len(r.Info) > 0 && bytes.TrimSpace(r.Info)[0] == '{' {
		_ = json.Unmarshal(r.Info, &mi)
	}
	out := SeriesInfo{
		Name:     firstNonEmpty(mi.Name, Str(fallbackName)),
		Plot:     firstNonEmpty(mi.Plot, mi.Description),
		Cast:     firstNonEmpty(mi.Cast, mi.Actors),
		Director: string(mi.Director),
		Genre:    string(mi.Genre),
		Year:     mi.year(),
		Rating:   string(mi.Rating),
		Cover:    firstNonEmpty(mi.Cover, mi.CoverBig, mi.MovieImage),
		Backdrop: mi.backdrop(),
		Trailer:  string(mi.Trailer),
	}

	var eps []Episode
	raw := bytes.TrimSpace(r.Episodes)
	if len(raw) > 0 {
		switch raw[0] {
		case '{':
			var m map[string]json.RawMessage
			if err := json.Unmarshal(raw, &m); err == nil {
				for key, v := range m {
					var list []Episode
					if json.Unmarshal(v, &list) != nil {
						continue
					}
					if n, err := strconv.ParseInt(key, 10, 64); err == nil {
						for i := range list {
							if list[i].Season == 0 {
								list[i].Season = Int(n)
							}
						}
					}
					eps = append(eps, list...)
				}
			}
		case '[':
			var nested [][]Episode
			if json.Unmarshal(raw, &nested) == nil {
				for _, l := range nested {
					eps = append(eps, l...)
				}
			} else {
				var flat []Episode
				_ = json.Unmarshal(raw, &flat)
				eps = flat
			}
		}
	}

	seasonNames := map[int64]string{}
	var seasons []struct {
		Num  Int `json:"season_number"`
		Name Str `json:"name"`
	}
	if json.Unmarshal(r.Seasons, &seasons) == nil {
		for _, s := range seasons {
			if s.Name != "" {
				seasonNames[int64(s.Num)] = string(s.Name)
			}
		}
	}

	bySeason := map[int64][]EpisodeOut{}
	for _, e := range eps {
		if e.ID == "" {
			continue
		}
		var ei episodeInfo
		if t := bytes.TrimSpace(e.RawInfo); len(t) > 0 && t[0] == '{' {
			_ = json.Unmarshal(t, &ei)
		}
		dur := string(ei.Duration)
		if dur == "" && ei.Secs > 0 {
			dur = (time.Duration(ei.Secs) * time.Second).String()
		}
		bySeason[int64(e.Season)] = append(bySeason[int64(e.Season)], EpisodeOut{
			ID: string(e.ID), Num: int64(e.Num), Season: int64(e.Season), Title: string(e.Title),
			Container: string(e.Container), Plot: string(ei.Plot), Duration: dur,
			Image: string(ei.Image), Air: firstNonEmpty(ei.Air, ei.Air2),
		})
	}
	nums := make([]int64, 0, len(bySeason))
	for n := range bySeason {
		nums = append(nums, n)
	}
	sort.Slice(nums, func(i, j int) bool {
		// Season 0 (specials) goes last.
		if (nums[i] == 0) != (nums[j] == 0) {
			return nums[j] == 0
		}
		return nums[i] < nums[j]
	})
	for _, n := range nums {
		list := bySeason[n]
		sort.SliceStable(list, func(i, j int) bool { return list[i].Num < list[j].Num })
		name := seasonNames[n]
		if name == "" {
			if n == 0 {
				name = "Specials"
			} else {
				name = "Season " + strconv.FormatInt(n, 10)
			}
		}
		out.Seasons = append(out.Seasons, SeasonOut{Season: n, Name: name, Episodes: list})
	}
	return out, nil
}

// MovieInfo is a movie's details from get_vod_info.
type MovieInfo struct {
	Name      string `json:"name"`
	Plot      string `json:"plot,omitempty"`
	Cast      string `json:"cast,omitempty"`
	Director  string `json:"director,omitempty"`
	Genre     string `json:"genre,omitempty"`
	Year      string `json:"year,omitempty"`
	Rating    string `json:"rating,omitempty"`
	Duration  string `json:"duration,omitempty"`
	Cover     string `json:"cover,omitempty"`
	Backdrop  string `json:"backdrop,omitempty"`
	Trailer   string `json:"trailer,omitempty"`
	Container string `json:"ext,omitempty"`
}

func parseMovieInfo(body []byte) (MovieInfo, error) {
	var r struct {
		Info      json.RawMessage `json:"info"`
		MovieData struct {
			Name      Str `json:"name"`
			Container Str `json:"container_extension"`
		} `json:"movie_data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return MovieInfo{}, err
	}
	var mi mediaInfo
	if t := bytes.TrimSpace(r.Info); len(t) > 0 && t[0] == '{' {
		_ = json.Unmarshal(t, &mi)
	}
	return MovieInfo{
		Name:      firstNonEmpty(r.MovieData.Name, mi.Name, mi.Title),
		Plot:      firstNonEmpty(mi.Plot, mi.Description),
		Cast:      firstNonEmpty(mi.Cast, mi.Actors),
		Director:  string(mi.Director),
		Genre:     string(mi.Genre),
		Year:      mi.year(),
		Rating:    string(mi.Rating),
		Duration:  string(mi.Duration),
		Cover:     firstNonEmpty(mi.MovieImage, mi.Cover, mi.CoverBig),
		Backdrop:  mi.backdrop(),
		Trailer:   string(mi.Trailer),
		Container: string(r.MovieData.Container),
	}, nil
}

// Programme is one EPG entry.
type Programme struct {
	Title   string `json:"title"`
	Desc    string `json:"desc,omitempty"`
	Start   int64  `json:"start"`
	Stop    int64  `json:"stop"`
	Archive bool   `json:"archive,omitempty"`
}

type epgListing struct {
	Title          Str `json:"title"`
	Description    Str `json:"description"`
	Start          Str `json:"start"`
	End            Str `json:"end"`
	StartTimestamp Int `json:"start_timestamp"`
	StopTimestamp  Int `json:"stop_timestamp"`
	HasArchive     Int `json:"has_archive"`
}

func parseEPG(body []byte, now time.Time) []Programme { return parseEPGList(body, now, false) }

// parseEPGList parses epg_listings; keepPast keeps programmes that ended.
func parseEPGList(body []byte, now time.Time, keepPast bool) []Programme {
	var r struct {
		Listings json.RawMessage `json:"epg_listings"`
	}
	if json.Unmarshal(body, &r) != nil {
		return nil
	}
	var list []epgListing
	if json.Unmarshal(r.Listings, &list) != nil {
		return nil
	}
	out := make([]Programme, 0, len(list))
	for _, l := range list {
		p := Programme{Title: decodeB64(string(l.Title)), Desc: decodeB64(string(l.Description)),
			Start: int64(l.StartTimestamp), Stop: int64(l.StopTimestamp), Archive: l.HasArchive > 0}
		if p.Start == 0 {
			p.Start = parseEPGTime(string(l.Start))
		}
		if p.Stop == 0 {
			p.Stop = parseEPGTime(string(l.End))
		}
		if !keepPast && p.Stop > 0 && p.Stop < now.Unix() {
			continue
		}
		if p.Title == "" {
			continue
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

func parseEPGTime(s string) int64 {
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05Z07:00", "20060102150405 -0700"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// decodeB64 decodes the base64 EPG text most panels send, falling back to
// the raw text when it isn't base64.
func decodeB64(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(s); err == nil && isText(b) {
			return strings.TrimSpace(string(b))
		}
	}
	return s
}

func isText(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, r := range string(b) {
		if r == 0xFFFD || (r < 0x20 && r != '\n' && r != '\r' && r != '\t') {
			return false
		}
	}
	return true
}
