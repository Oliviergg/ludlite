# ludlite

Explorateur PostgreSQL léger pensé pour les agents : un seul binaire qui expose
un serveur **MCP** (SQL en lecture seule, notes métier, dashboards) et une
**page web** qui affiche les dashboards créés par l'agent.

```
ludlite serve --db postgres://… --dir ./projet      # MCP sur /mcp + interface web
ludlite mcp   --db postgres://… --dir ./projet      # MCP sur stdio
ludlite init  --dir ./projet
```

Options : `--addr` (défaut 127.0.0.1:8080), `--url` (URL publique, pour les liens
donnés aux agents), `--token` (exigé sur /mcp et /api : en-tête `Authorization: Bearer`,
ou `/?token=…` dans le navigateur), `--timeout` (30s par requête).
Variables équivalentes : `DATABASE_URL`, `LUDLITE_DIR`, `LUDLITE_ADDR`, `LUDLITE_URL`, `LUDLITE_TOKEN`.

## Le projet = un dossier de fichiers (à versionner)

```
projet/
  notes/index.md          contexte général, envoyé à l'agent à la connexion
  notes/<nom>.md          notes thématiques ; front matter facultatif :
                            description: …
                            tables: [public.articles]   -> jointe à describe_table
  dashboards/<id>.yaml    dashboards (filtres + tuiles SQL/viz)
```

## Outils MCP

| Outil | Rôle |
|---|---|
| `list_tables`, `describe_table` | schéma, commentaires, stats `pg_stats`, clés, index, exemples, notes liées |
| `run_query`, `explain_query` | SQL en lecture seule, résultat compact (colonnes + lignes) |
| `list_notes`, `read_note`, `write_note` | couche de connaissance métier |
| `list_dashboards`, `get_dashboard`, `upsert_dashboard` | dashboards et filtres |
| `test_tile`, `upsert_tile`, `remove_tile` | tuiles : exécutées et vérifiées **avant** d'être enregistrées |

Les filtres s'écrivent `:nom` dans le SQL et deviennent des paramètres typés
(`text`, `int`, `number`, `date`, `bool`). Une valeur vide vaut NULL :
`where (:agence is null or agence = :agence)`.

Types de viz : `kpi`, `table`, `bar`, `line`, `area`, `scatter`, `pie` (+ `spec`
Vega-Lite libre). La page web recharge un dashboard dès que l'agent le modifie.

## Brancher un client

Claude Code : `claude mcp add --transport http ludlite http://127.0.0.1:8080/mcp`

Claude Desktop (stdio) :
```json
{ "mcpServers": { "ludlite": { "command": "/chemin/ludlite",
  "args": ["mcp", "--db", "postgres://lecteur:…@hôte/base", "--dir", "/chemin/projet"] } } }
```

## Sécurité

- Chaque requête : transaction `READ ONLY`, `statement_timeout`, une seule instruction
  (protocole étendu), seules SELECT/WITH/VALUES/TABLE/EXPLAIN/SHOW acceptées,
  lecture par curseur (jamais plus de `limit+1` lignes rapatriées).
- **Utilise quand même un rôle PG dédié en lecture seule** (`GRANT SELECT` limité,
  `REVOKE` sur les tables sensibles) : c'est la seule vraie frontière.

## Installation

Binaires (Linux, macOS, Windows ; amd64 et arm64) : page [Releases](https://github.com/Oliviergg/ludlite/releases).
Une release est publiée par GitHub Actions à chaque tag `vX.Y.Z`.

Ou `go install github.com/oliviergg/ludlite@latest` (Go 1.26+), ou `./build.sh` (Docker, Go non requis) → `bin/ludlite`, binaire statique.

## Licence

MIT, voir [LICENSE](LICENSE).
