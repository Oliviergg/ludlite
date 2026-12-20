package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type App struct {
	db      *DB
	proj    *Project
	baseURL string // public URL of the web UI, for links given to agents
}

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version = "dev"

// RunTile binds the dashboard filters (defaults overridden by values) and runs the SQL.
func (a *App) RunTile(ctx context.Context, d *Dashboard, sql string, values map[string]any, o QueryOpts) (*Result, error) {
	types := map[string]string{}
	vals := map[string]any{}
	if d != nil {
		types = d.ParamTypes()
		vals = d.Defaults()
	}
	for k, v := range values {
		vals[k] = v
	}
	bound, args, err := BindNamed(sql, types, vals)
	if err != nil {
		return nil, err
	}
	return a.db.Query(ctx, bound, args, o)
}

func checkVizColumns(v Viz, res *Result) error {
	var names []string
	for _, c := range res.Columns {
		names = append(names, c.Name)
	}
	for _, f := range []struct{ role, col string }{{"x", v.X}, {"y", v.Y}, {"color", v.Color}} {
		if f.col != "" && !slices.Contains(names, f.col) {
			return fmt.Errorf("viz.%s = %q absent du résultat (colonnes : %s)", f.role, f.col, strings.Join(names, ", "))
		}
	}
	switch v.Type {
	case "bar", "line", "area", "scatter", "pie":
		if v.X == "" || v.Y == "" {
			return fmt.Errorf("viz %s : x et y sont obligatoires", v.Type)
		}
	}
	return nil
}

func (a *App) dashURL(id string) string { return a.baseURL + "/d/" + id }

func (a *App) instructions() string {
	var b strings.Builder
	b.WriteString(`Ce serveur donne un accès en lecture seule à une base PostgreSQL, avec des notes métier et des dashboards.

Méthode :
1. Les notes métier priment sur ce que tu crois savoir : lis celles qui concernent la question (read_note) avant d'écrire du SQL.
2. Repère les tables avec list_tables, puis describe_table (colonnes, commentaires, clés, valeurs fréquentes, notes liées).
3. Teste avec run_query : ajoute des LIMIT et agrège côté SQL plutôt que de rapatrier des lignes.
4. Pour un dashboard : upsert_dashboard (titre, filtres), puis upsert_tile pour chaque tuile. La tuile est exécutée avant d'être enregistrée ; corrige le SQL si elle échoue. Les filtres s'écrivent :nom dans le SQL ; une valeur vide vaut NULL, d'où le motif (:agence is null or agence = :agence).
5. Quand tu apprends quelque chose de durable sur les données (piège, jointure, définition), propose de l'enregistrer avec write_note.
`)
	notes, _ := a.proj.ListNotes()
	for _, n := range notes {
		if n.Name == "index" {
			b.WriteString("\n--- Note générale (index) ---\n")
			b.WriteString(truncate(n.Body, 8000))
			b.WriteString("\n")
		}
	}
	var others []string
	for _, n := range notes {
		if n.Name == "index" {
			continue
		}
		line := "- " + n.Name
		if n.Title != "" {
			line += " — " + n.Title
		}
		if n.Description != "" {
			line += " : " + n.Description
		}
		others = append(others, line)
	}
	if len(others) > 0 {
		b.WriteString("\nNotes disponibles (read_note) :\n" + strings.Join(others, "\n") + "\n")
	}
	if ds, _ := a.proj.ListDashboards(); len(ds) > 0 {
		b.WriteString("\nDashboards existants :\n")
		for _, d := range ds {
			fmt.Fprintf(&b, "- %s — %s (%d tuiles)\n", d.ID, d.Title, len(d.Tiles))
		}
	}
	return b.String()
}

// ---------- tool inputs ----------

type listTablesIn struct {
	Schema string `json:"schema,omitempty" jsonschema:"limiter à un schéma"`
	Search string `json:"search,omitempty" jsonschema:"texte cherché dans le nom ou le commentaire"`
}
type describeIn struct {
	Table      string `json:"table" jsonschema:"nom de la table, de préférence schema.table"`
	SampleRows int    `json:"sample_rows,omitempty" jsonschema:"nombre de lignes d'exemple (défaut 3, 0 pour aucune)"`
}
type runQueryIn struct {
	SQL   string `json:"sql" jsonschema:"une seule requête de lecture"`
	Limit int    `json:"limit,omitempty" jsonschema:"lignes renvoyées (défaut 50, max 1000)"`
}
type explainIn struct {
	SQL     string `json:"sql"`
	Analyze bool   `json:"analyze,omitempty" jsonschema:"exécute réellement la requête pour mesurer les temps"`
}
type noteIn struct {
	Name string `json:"name" jsonschema:"nom de la note (sans .md)"`
}
type writeNoteIn struct {
	Name    string `json:"name" jsonschema:"nom de la note (minuscules, -, _) ; index = note générale"`
	Content string `json:"content" jsonschema:"Markdown ; front matter YAML facultatif : description, tables (liste schema.table)"`
}
type dashIn struct {
	ID string `json:"id"`
}
type upsertDashIn struct {
	ID          string   `json:"id" jsonschema:"identifiant (minuscules, -, _)"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Filters     []Filter `json:"filters,omitempty" jsonschema:"remplace la liste des filtres si fournie"`
}
type testTileIn struct {
	Dashboard string         `json:"dashboard,omitempty" jsonschema:"dashboard dont on reprend les filtres"`
	SQL       string         `json:"sql"`
	Viz       *Viz           `json:"viz,omitempty"`
	Values    map[string]any `json:"values,omitempty" jsonschema:"valeurs de filtres à tester"`
}
type upsertTileIn struct {
	Dashboard string `json:"dashboard"`
	Tile      Tile   `json:"tile"`
	After     string `json:"after,omitempty" jsonschema:"insérer après cette tuile (nouvelle tuile) ; défaut : à la fin"`
}
type removeTileIn struct {
	Dashboard string `json:"dashboard"`
	TileID    string `json:"tile_id"`
}

func ro(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true}
}

func (a *App) NewMCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "ludlite", Version: version},
		&mcp.ServerOptions{Instructions: a.instructions()})

	mcp.AddTool(s, &mcp.Tool{Name: "list_tables", Annotations: ro("Lister les tables"),
		Description: "Liste les tables et vues lisibles, avec le nombre de lignes estimé et le commentaire."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in listTablesIn) (*mcp.CallToolResult, any, error) {
			ts, err := a.db.ListTables(ctx, in.Schema, in.Search)
			return nil, map[string]any{"tables": ts}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "describe_table", Annotations: ro("Décrire une table"),
		Description: "Colonnes (type, commentaire, taux de NULL, valeurs fréquentes), clés, index, tables qui la référencent, définition des vues, exemples de lignes et notes métier liées."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in describeIn) (*mcp.CallToolResult, any, error) {
			if in.SampleRows == 0 {
				in.SampleRows = 3
			}
			t, err := a.db.DescribeTable(ctx, in.Table, max(in.SampleRows, 0))
			if err != nil {
				return nil, nil, err
			}
			t.Notes = a.proj.NotesForTable(t.Name)
			return nil, t, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "run_query", Annotations: ro("Exécuter du SQL"),
		Description: "Exécute une requête de lecture (SELECT, WITH, VALUES, TABLE, EXPLAIN, SHOW) dans une transaction en lecture seule, avec délai maximal. Renvoie colonnes, lignes (tableaux) et truncated si la limite est atteinte."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in runQueryIn) (*mcp.CallToolResult, any, error) {
			limit := in.Limit
			if limit <= 0 {
				limit = 50
			}
			res, err := a.db.Query(ctx, in.SQL, nil, QueryOpts{Limit: min(limit, 1000), MaxCell: 500})
			return nil, res, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "explain_query", Annotations: ro("Plan d'exécution"),
		Description: "Plan d'exécution PostgreSQL d'une requête, pour comprendre une lenteur."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in explainIn) (*mcp.CallToolResult, any, error) {
			opts := "(COSTS true)"
			if in.Analyze {
				opts = "(ANALYZE true, BUFFERS true)"
			}
			if kw := firstKeyword(in.SQL); kw != "select" && kw != "with" && kw != "values" && kw != "table" {
				return nil, nil, errors.New("explain_query attend une requête SELECT")
			}
			res, err := a.db.Query(ctx, "EXPLAIN "+opts+" "+cleanSQL(in.SQL), nil, QueryOpts{Limit: 500})
			if err != nil {
				return nil, nil, err
			}
			var lines []string
			for _, r := range res.Rows {
				lines = append(lines, fmt.Sprint(r[0]))
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Join(lines, "\n")}}}, nil, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_notes", Annotations: ro("Lister les notes"),
		Description: "Liste les notes métier (nom, titre, description, tables liées)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			ns, err := a.proj.ListNotes()
			for i := range ns {
				ns[i].Body = ""
			}
			return nil, map[string]any{"notes": ns}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "read_note", Annotations: ro("Lire une note"),
		Description: "Lit une note métier."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in noteIn) (*mcp.CallToolResult, any, error) {
			n, err := a.proj.ReadNote(in.Name)
			return nil, n, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "write_note", Annotations: &mcp.ToolAnnotations{Title: "Écrire une note"},
		Description: "Crée ou remplace une note métier (Markdown). Relis-la d'abord avec read_note si elle existe : le contenu est remplacé en entier."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in writeNoteIn) (*mcp.CallToolResult, any, error) {
			if err := a.proj.WriteNote(in.Name, in.Content); err != nil {
				return nil, nil, err
			}
			return nil, map[string]any{"saved": in.Name}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "list_dashboards", Annotations: ro("Lister les dashboards"),
		Description: "Liste les dashboards avec leur URL."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
			ds, err := a.proj.ListDashboards()
			var out []map[string]any
			for _, d := range ds {
				out = append(out, map[string]any{"id": d.ID, "title": d.Title, "description": d.Description, "tiles": len(d.Tiles), "url": a.dashURL(d.ID)})
			}
			return nil, map[string]any{"dashboards": out}, err
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_dashboard", Annotations: ro("Lire un dashboard"),
		Description: "Renvoie un dashboard complet : filtres, tuiles (SQL et viz) et URL."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in dashIn) (*mcp.CallToolResult, any, error) {
			d, err := a.proj.GetDashboard(in.ID)
			if err != nil {
				return nil, nil, err
			}
			return nil, map[string]any{"dashboard": d, "url": a.dashURL(d.ID)}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "upsert_dashboard", Annotations: &mcp.ToolAnnotations{Title: "Créer ou modifier un dashboard", IdempotentHint: true},
		Description: "Crée un dashboard ou modifie son titre, sa description et ses filtres. Les tuiles existantes sont conservées. Filtres : name, label, type (text, int, number, date, bool), default, options_sql."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in upsertDashIn) (*mcp.CallToolResult, any, error) {
			d, err := a.proj.UpdateDashboard(in.ID, true, func(d *Dashboard) error {
				d.Title, d.Description = in.Title, in.Description
				if in.Filters != nil {
					d.Filters = in.Filters
				}
				return nil
			})
			if err != nil {
				return nil, nil, err
			}
			return nil, map[string]any{"dashboard": d.ID, "url": a.dashURL(d.ID), "filters": d.Filters, "tiles": len(d.Tiles)}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "test_tile", Annotations: ro("Tester une tuile"),
		Description: "Exécute le SQL d'une tuile avec les filtres d'un dashboard, sans rien enregistrer. Renvoie un aperçu et vérifie les colonnes de viz."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in testTileIn) (*mcp.CallToolResult, any, error) {
			var d *Dashboard
			if in.Dashboard != "" {
				var err error
				if d, err = a.proj.GetDashboard(in.Dashboard); err != nil {
					return nil, nil, err
				}
			}
			res, err := a.RunTile(ctx, d, in.SQL, in.Values, QueryOpts{Limit: 20, MaxCell: 200})
			if err != nil {
				return nil, nil, err
			}
			if in.Viz != nil {
				if err := checkVizColumns(*in.Viz, res); err != nil {
					return nil, nil, err
				}
			}
			return nil, res, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "upsert_tile", Annotations: &mcp.ToolAnnotations{Title: "Ajouter ou modifier une tuile", IdempotentHint: true},
		Description: `Ajoute une tuile à un dashboard, ou la remplace si son id existe. Le SQL est exécuté avec les valeurs par défaut des filtres : en cas d'erreur, rien n'est enregistré.
viz.type : kpi (y = valeur de la 1re ligne, unit facultatif), table, bar, line, area, scatter, pie (x = catégorie, y = valeur). color sépare les séries. spec permet d'ajouter du Vega-Lite. width : 1 à 12 (défaut 6).`},
		func(ctx context.Context, _ *mcp.CallToolRequest, in upsertTileIn) (*mcp.CallToolResult, any, error) {
			d, err := a.proj.GetDashboard(in.Dashboard)
			if err != nil {
				return nil, nil, err
			}
			t := in.Tile
			t.SQL = cleanSQL(t.SQL)
			if t.Width == 0 {
				t.Width = 6
			}
			res, err := a.RunTile(ctx, d, t.SQL, nil, QueryOpts{Limit: 5, MaxCell: 120})
			if err != nil {
				return nil, nil, fmt.Errorf("tuile non enregistrée : %w", err)
			}
			if err := checkVizColumns(t.Viz, res); err != nil {
				return nil, nil, fmt.Errorf("tuile non enregistrée : %w", err)
			}
			d, err = a.proj.UpdateDashboard(in.Dashboard, false, func(d *Dashboard) error {
				if i := d.TileIndex(t.ID); i >= 0 {
					d.Tiles[i] = t
				} else if j := d.TileIndex(in.After); in.After != "" && j >= 0 {
					d.Tiles = slices.Insert(d.Tiles, j+1, t)
				} else {
					d.Tiles = append(d.Tiles, t)
				}
				return nil
			})
			if err != nil {
				return nil, nil, err
			}
			return nil, map[string]any{"saved": t.ID, "url": a.dashURL(d.ID), "preview": res}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "remove_tile", Annotations: &mcp.ToolAnnotations{Title: "Retirer une tuile", DestructiveHint: ptr(true)},
		Description: "Retire une tuile d'un dashboard."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in removeTileIn) (*mcp.CallToolResult, any, error) {
			_, err := a.proj.UpdateDashboard(in.Dashboard, false, func(d *Dashboard) error {
				i := d.TileIndex(in.TileID)
				if i < 0 {
					return fmt.Errorf("tuile %q introuvable", in.TileID)
				}
				d.Tiles = slices.Delete(d.Tiles, i, i+1)
				return nil
			})
			if err != nil {
				return nil, nil, err
			}
			return nil, map[string]any{"removed": in.TileID}, nil
		})

	return s
}

func ptr[T any](v T) *T { return &v }
