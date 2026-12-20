package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// Project is a folder of plain files, meant to live in git:
//
//	notes/index.md          general context, sent to agents on connect
//	notes/<name>.md         topic notes (optional YAML front matter: description, tables)
//	dashboards/<id>.yaml    dashboards
type Project struct {
	dir string
	mu  sync.Mutex
}

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

func checkID(kind, id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("%s %q invalide : minuscules, chiffres, - et _ (64 max)", kind, id)
	}
	return nil
}

func (p *Project) Init() error {
	for _, d := range []string{"notes", "dashboards"} {
		if err := os.MkdirAll(filepath.Join(p.dir, d), 0o755); err != nil {
			return err
		}
	}
	idx := filepath.Join(p.dir, "notes", "index.md")
	if _, err := os.Stat(idx); errors.Is(err, os.ErrNotExist) {
		return os.WriteFile(idx, []byte(defaultIndexNote), 0o644)
	}
	return nil
}

const defaultIndexNote = `# Contexte général

Décris ici la base : à quoi elle sert, les tables principales, le vocabulaire métier,
les pièges connus (doublons, lignes supprimées logiquement, fuseaux horaires…).
Ce texte est envoyé à chaque agent qui se connecte.
`

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------- notes ----------

type Note struct {
	Name        string   `json:"name"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Tables      []string `json:"tables,omitempty"`
	Body        string   `json:"body,omitempty"`
}

func parseNote(name, raw string) Note {
	n := Note{Name: name, Body: raw}
	if strings.HasPrefix(raw, "---\n") {
		if end := strings.Index(raw[4:], "\n---"); end >= 0 {
			var fm struct {
				Description string   `yaml:"description"`
				Tables      []string `yaml:"tables"`
			}
			if yaml.Unmarshal([]byte(raw[4:4+end]), &fm) == nil {
				n.Description, n.Tables = fm.Description, fm.Tables
			}
			n.Body = strings.TrimLeft(raw[4+end+4:], "\n")
		}
	}
	for _, line := range strings.Split(n.Body, "\n") {
		if strings.HasPrefix(line, "# ") {
			n.Title = strings.TrimSpace(line[2:])
			break
		}
	}
	return n
}

func (p *Project) ReadNote(name string) (Note, error) {
	if err := checkID("note", name); err != nil {
		return Note{}, err
	}
	b, err := os.ReadFile(filepath.Join(p.dir, "notes", name+".md"))
	if err != nil {
		return Note{}, fmt.Errorf("note %q introuvable", name)
	}
	return parseNote(name, string(b)), nil
}

func (p *Project) ListNotes() ([]Note, error) {
	files, err := filepath.Glob(filepath.Join(p.dir, "notes", "*.md"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []Note
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".md")
		if !idRe.MatchString(name) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		out = append(out, parseNote(name, string(b)))
	}
	return out, nil
}

func (p *Project) WriteNote(name, content string) error {
	if err := checkID("note", name); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := os.MkdirAll(filepath.Join(p.dir, "notes"), 0o755); err != nil {
		return err
	}
	return writeAtomic(filepath.Join(p.dir, "notes", name+".md"), []byte(strings.TrimSpace(content)+"\n"))
}

// NotesForTable returns the notes whose front matter lists the table.
func (p *Project) NotesForTable(table string) []Note {
	notes, _ := p.ListNotes()
	short := table
	if i := strings.IndexByte(table, '.'); i >= 0 && table[:i] == "public" {
		short = table[i+1:]
	}
	var out []Note
	for _, n := range notes {
		if slices.Contains(n.Tables, table) || slices.Contains(n.Tables, short) {
			out = append(out, n)
		}
	}
	return out
}

// ---------- dashboards ----------

type Filter struct {
	Name       string `yaml:"name" json:"name" jsonschema:"nom du paramètre, utilisé dans le SQL sous la forme :nom"`
	Label      string `yaml:"label,omitempty" json:"label,omitempty"`
	Type       string `yaml:"type" json:"type" jsonschema:"text, int, number, date ou bool"`
	Default    any    `yaml:"default,omitempty" json:"default,omitempty" jsonschema:"valeur par défaut ; vide = NULL (aucun filtre)"`
	OptionsSQL string `yaml:"options_sql,omitempty" json:"options_sql,omitempty" jsonschema:"requête facultative dont la 1re colonne donne les choix proposés"`
}

type Viz struct {
	Type  string         `yaml:"type" json:"type" jsonschema:"kpi, table, bar, line, area, scatter ou pie"`
	X     string         `yaml:"x,omitempty" json:"x,omitempty" jsonschema:"colonne en abscisse (catégorie pour pie)"`
	Y     string         `yaml:"y,omitempty" json:"y,omitempty" jsonschema:"colonne de valeur (kpi, bar, line, area, scatter, pie)"`
	Color string         `yaml:"color,omitempty" json:"color,omitempty" jsonschema:"colonne qui sépare les séries"`
	Unit  string         `yaml:"unit,omitempty" json:"unit,omitempty" jsonschema:"unité affichée après un kpi"`
	Spec  map[string]any `yaml:"spec,omitempty" json:"spec,omitempty" jsonschema:"spec Vega-Lite fusionnée par-dessus (les données sont injectées)"`
}

type Tile struct {
	ID          string `yaml:"id" json:"id"`
	Title       string `yaml:"title" json:"title"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	SQL         string `yaml:"sql" json:"sql" jsonschema:"une seule requête de lecture ; les filtres s'utilisent avec :nom"`
	Viz         Viz    `yaml:"viz" json:"viz"`
	Width       int    `yaml:"width,omitempty" json:"width,omitempty" jsonschema:"largeur sur 12 colonnes (défaut 6)"`
}

type Dashboard struct {
	ID          string   `yaml:"-" json:"id"`
	Title       string   `yaml:"title" json:"title"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	Filters     []Filter `yaml:"filters,omitempty" json:"filters,omitempty"`
	Tiles       []Tile   `yaml:"tiles" json:"tiles"`
	Version     int64    `yaml:"-" json:"version"`
}

func (d *Dashboard) ParamTypes() map[string]string {
	m := map[string]string{}
	for _, f := range d.Filters {
		m[f.Name] = f.Type
	}
	return m
}

func (d *Dashboard) Defaults() map[string]any {
	m := map[string]any{}
	for _, f := range d.Filters {
		m[f.Name] = f.Default
	}
	return m
}

func (d *Dashboard) TileIndex(id string) int {
	return slices.IndexFunc(d.Tiles, func(t Tile) bool { return t.ID == id })
}

func (p *Project) dashPath(id string) string {
	return filepath.Join(p.dir, "dashboards", id+".yaml")
}

func (p *Project) GetDashboard(id string) (*Dashboard, error) {
	if err := checkID("dashboard", id); err != nil {
		return nil, err
	}
	path := p.dashPath(id)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("dashboard %q introuvable", id)
	}
	d := &Dashboard{}
	if err := yaml.Unmarshal(b, d); err != nil {
		return nil, fmt.Errorf("dashboard %q : YAML invalide : %w", id, err)
	}
	d.ID = id
	if d.Tiles == nil {
		d.Tiles = []Tile{}
	}
	if st, err := os.Stat(path); err == nil {
		d.Version = st.ModTime().UnixNano()
	}
	return d, nil
}

func (p *Project) ListDashboards() ([]*Dashboard, error) {
	files, err := filepath.Glob(filepath.Join(p.dir, "dashboards", "*.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var out []*Dashboard
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".yaml")
		if d, err := p.GetDashboard(id); err == nil {
			out = append(out, d)
		}
	}
	return out, nil
}

func (p *Project) SaveDashboard(d *Dashboard) error {
	if err := checkID("dashboard", d.ID); err != nil {
		return err
	}
	if err := validateDashboard(d); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(d); err != nil {
		return err
	}
	b := buf.Bytes()
	if err := os.MkdirAll(filepath.Join(p.dir, "dashboards"), 0o755); err != nil {
		return err
	}
	return writeAtomic(p.dashPath(d.ID), b)
}

// UpdateDashboard loads (or creates), mutates and saves a dashboard under lock.
func (p *Project) UpdateDashboard(id string, create bool, fn func(*Dashboard) error) (*Dashboard, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	d, err := p.GetDashboard(id)
	if err != nil {
		if !create || checkID("dashboard", id) != nil {
			return nil, err
		}
		d = &Dashboard{ID: id, Tiles: []Tile{}}
	}
	if err := fn(d); err != nil {
		return nil, err
	}
	if err := p.SaveDashboard(d); err != nil {
		return nil, err
	}
	return p.GetDashboard(id)
}

var vizTypes = []string{"kpi", "table", "bar", "line", "area", "scatter", "pie"}

func validateDashboard(d *Dashboard) error {
	if strings.TrimSpace(d.Title) == "" {
		return errors.New("le dashboard doit avoir un titre")
	}
	seen := map[string]bool{}
	for _, f := range d.Filters {
		if !isIdentName(f.Name) {
			return fmt.Errorf("filtre %q : nom invalide", f.Name)
		}
		if _, ok := paramTypes[f.Type]; !ok {
			return fmt.Errorf("filtre %q : type %q inconnu (text, int, number, date, bool)", f.Name, f.Type)
		}
		if seen[f.Name] {
			return fmt.Errorf("filtre %q en double", f.Name)
		}
		seen[f.Name] = true
	}
	ids := map[string]bool{}
	for _, t := range d.Tiles {
		if err := checkID("tuile", t.ID); err != nil {
			return err
		}
		if ids[t.ID] {
			return fmt.Errorf("tuile %q en double", t.ID)
		}
		ids[t.ID] = true
		if !slices.Contains(vizTypes, t.Viz.Type) {
			return fmt.Errorf("tuile %q : viz.type %q inconnu (%s)", t.ID, t.Viz.Type, strings.Join(vizTypes, ", "))
		}
		if t.Width < 0 || t.Width > 12 {
			return fmt.Errorf("tuile %q : width entre 1 et 12", t.ID)
		}
	}
	return nil
}

func isIdentName(s string) bool {
	if s == "" || !isIdentStart(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isIdent(s[i]) {
			return false
		}
	}
	return true
}
