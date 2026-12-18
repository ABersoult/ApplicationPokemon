package main

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed index.tmpl.html
var templateFS embed.FS

var indexTmpl = template.Must(template.ParseFS(templateFS, "index.tmpl.html"))

const wavuBase = "https://wank.wavu.wiki"

var (
	idRe        = regexp.MustCompile(`^[A-Za-z0-9]{8,16}$`)
	client      = &http.Client{Timeout: 20 * time.Second}
	errNotFound = errors.New("joueur introuvable sur Wavu Wank")
	rowRe       = regexp.MustCompile(`(?is)<tr[^>]*>(.*?)</tr>`)
	cellRe      = regexp.MustCompile(`(?is)<td[^>]*>(.*?)</td>`)
	anchorRe    = regexp.MustCompile(`(?is)<a\s[^>]*href="([^"]*)"[^>]*>(.*?)</a>`)
	tagRe       = regexp.MustCompile(`(?s)<[^>]*>`)
	datetimeRe  = regexp.MustCompile(`datetime="([^"]+)"`)
	roundsRe    = regexp.MustCompile(`^(\d+)\s*-\s*(\d+)$`)
	myCellRe    = regexp.MustCompile(`^(.+?)\s+(\d+)\s+([+-]\d+)$`)
	oppCellRe   = regexp.MustCompile(`^(\d+)\s+([+-]\d+)\s+(.+)$`)
	titleRe     = regexp.MustCompile(`(?is)<title>(.*?)</title>`)
)

// ---------- Cache + appel à Wavu Wank ----------

type entry struct {
	at   time.Time
	page []byte
}

var (
	cacheMu sync.Mutex
	cache   = map[string]entry{}
	fetchMu sync.Mutex
)

func fetchPage(id string) ([]byte, error) {
	cacheMu.Lock()
	if e, ok := cache[id]; ok && time.Since(e.at) < 5*time.Minute {
		cacheMu.Unlock()
		return e.page, nil
	}
	cacheMu.Unlock()

	fetchMu.Lock()
	defer fetchMu.Unlock()

	req, err := http.NewRequest("GET", wavuBase+"/player/"+id, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "quelpoke-tekken-dashboard/1.0 (projet perso)")
	req.Header.Set("Accept", "text/html")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Wavu Wank a répondu %d", resp.StatusCode)
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return nil, err
	}

	cacheMu.Lock()
	if len(cache) > 200 {
		cache = map[string]entry{}
	}
	cache[id] = entry{time.Now(), page}
	cacheMu.Unlock()
	return page, nil
}

// ---------- Modèle ----------

type Side struct {
	Name   string `json:"name"`
	Char   string `json:"char"`
	Rating int    `json:"rating"`
	Rounds int    `json:"rounds"`
}

type Game struct {
	At     int64  `json:"at"`
	Me     Side   `json:"me"`
	Opp    Side   `json:"opp"`
	Result string `json:"result"`
}

type Player struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Games []Game `json:"games"`
}

func text(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "−", "-")
	return strings.Join(strings.Fields(s), " ")
}

func parseWhen(cell string) int64 {
	if m := datetimeRe.FindStringSubmatch(cell); m != nil {
		if t, err := time.Parse(time.RFC3339, m[1]); err == nil {
			return t.Unix()
		}
	}
	if t, err := time.Parse("2 Jan 06 15:04", text(cell)); err == nil {
		return t.Unix()
	}
	return 0
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func parsePlayer(id string, page []byte) (*Player, error) {
	p := &Player{ID: id}
	for _, rm := range rowRe.FindAllSubmatch(page, -1) {
		cells := cellRe.FindAllStringSubmatch(string(rm[1]), -1)
		if len(cells) < 4 {
			continue
		}
		rounds := roundsRe.FindStringSubmatch(text(cells[2][1]))
		a1 := anchorRe.FindStringSubmatch(cells[1][1])
		a3 := anchorRe.FindStringSubmatch(cells[3][1])
		if rounds == nil || a1 == nil || a3 == nil {
			continue
		}
		my := myCellRe.FindStringSubmatch(text(anchorRe.ReplaceAllString(cells[1][1], " ")))
		op := oppCellRe.FindStringSubmatch(text(anchorRe.ReplaceAllString(cells[3][1], " ")))
		if my == nil || op == nil {
			continue
		}

		r1, r2 := atoi(rounds[1]), atoi(rounds[2])
		g := Game{
			At: parseWhen(cells[0][1]),
			Me: Side{
				Name: text(a1[2]), Char: my[1],
				Rating: atoi(my[2]) + atoi(my[3]), Rounds: r1,
			},
			Opp: Side{
				Name: text(a3[2]), Char: op[3],
				Rating: atoi(op[1]) + atoi(op[2]), Rounds: r2,
			},
			Result: "unknown",
		}
		if r1 > r2 {
			g.Result = "win"
		} else if r1 < r2 {
			g.Result = "loss"
		}
		p.Games = append(p.Games, g)
	}

	if len(p.Games) == 0 {
		title := ""
		if m := titleRe.FindSubmatch(page); m != nil {
			title = text(string(m[1]))
		}
		return nil, fmt.Errorf("aucun combat lu dans la page (titre %q, %d octets) : profil sans combats classés ou page modifiée", title, len(page))
	}
	p.Name = p.Games[0].Me.Name
	return p, nil
}

// ---------- Configuration ----------

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func cleanID(s string) string {
	s = strings.TrimSpace(s)
	return strings.NewReplacer("-", "", " ", "").Replace(s)
}

func playerID() string {
	return cleanID(env("PLAYER_ID", "4dAgy6jd5rrj"))
}

func mainChar() string {
	mc := strings.TrimSpace(env("MAIN_CHAR", "Reina"))
	if strings.EqualFold(mc, "all") {
		return ""
	}
	return mc
}

func keepMainChar(p *Player) {
	mc := mainChar()
	if mc == "" {
		return
	}
	kept := p.Games[:0]
	for _, g := range p.Games {
		if strings.EqualFold(g.Me.Char, mc) {
			kept = append(kept, g)
		}
	}
	p.Games = kept
}

// ---------- HTTP ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, err error) {
	code := http.StatusBadGateway
	if errors.Is(err, errNotFound) {
		code = http.StatusNotFound
	}
	log.Println("[ERR]", err)
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func handlePlayer(w http.ResponseWriter, r *http.Request) {
	id := playerID()
	if !idRe.MatchString(id) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "PLAYER_ID invalide (12 caractères attendus)"})
		return
	}
	page, err := fetchPage(id)
	if err != nil {
		apiError(w, err)
		return
	}
	p, err := parsePlayer(id, page)
	if err != nil {
		apiError(w, err)
		return
	}
	keepMainChar(p)
	writeJSON(w, http.StatusOK, p)
}

func handleRaw(w http.ResponseWriter, r *http.Request) {
	page, err := fetchPage(playerID())
	if err != nil {
		apiError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(page)
}

// ---------- Zone secrète : galerie de photos et vidéos ----------

var photoExt = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true,
	".mp4": true, ".webm": true,
}

func photosDir() string { return env("PHOTOS_DIR", "photos") }

func codeOK(r *http.Request) bool {
	c := env("SECRET_CODE", "")
	if c == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("code")), []byte(c)) == 1
}

func handlePhotos(w http.ResponseWriter, r *http.Request) {
	if !codeOK(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "code requis"})
		return
	}
	suffix := ""
	if c := env("SECRET_CODE", ""); c != "" {
		suffix = "?code=" + url.QueryEscape(c)
	}
	urls := []string{}
	if entries, err := os.ReadDir(photosDir()); err == nil {
		for _, e := range entries {
			if !e.IsDir() && photoExt[strings.ToLower(filepath.Ext(e.Name()))] {
				// URL relative : fonctionne avec le préfixe public configuré dans index.tmpl.html.
				urls = append(urls, "photos/"+url.PathEscape(e.Name())+suffix)
			}
		}
	}
	for _, u := range strings.Split(env("PHOTO_URLS", ""), ",") {
		if u = strings.TrimSpace(u); strings.HasPrefix(u, "https://") {
			urls = append(urls, u)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"photos": urls})
}

func handlePhoto(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !codeOK(r) || name != filepath.Base(name) || !photoExt[strings.ToLower(filepath.Ext(name))] {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, filepath.Join(photosDir(), name))
}

func index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data := map[string]string{
		"Version":  env("APP_VERSION", "dev"),
		"MainChar": mainChar(),
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := indexTmpl.ExecuteTemplate(w, "index.tmpl.html", data); err != nil {
		log.Println("[ERR] template:", err)
	}
}

func main() {
	listen := fmt.Sprintf("%s:%s", env("ADDR", "0.0.0.0"), env("PORT", "8082"))
	log.Printf("starting quelpoke app on http://%s", listen)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /api/player", handlePlayer)
	mux.HandleFunc("GET /api/raw", handleRaw)
	mux.HandleFunc("GET /api/photos", handlePhotos)
	mux.HandleFunc("GET /photos/{name}", handlePhoto)
	mux.HandleFunc("GET /", index)

	srv := &http.Server{
		Addr:              listen,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		// Désactivé pour ne pas interrompre le transfert des vidéos longues.
		WriteTimeout: 0,
		IdleTimeout:  60 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal("failed to listen and serve:", err)
	}
}
