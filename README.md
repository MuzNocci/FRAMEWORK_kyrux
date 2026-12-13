# KYRUX FRAMEWORK
Criado e desenvolvido por Müller Nocciolli.
Contato: muller.nocciolli@gmail.com
Site: www.nocciolli.com.br
Documentação: framework.kyrux.com.br/docs/


## VISÃO GERAL
Framework web em Go baseado em SSR, EventBus e Realtime invisível.


## INSTALAÇÃO
```bash
curl -fsSL https://framework.kyrux.com.br/install.sh | sh   # instala o krx (requer Go 1.26.2+)
krx new meu-projeto                                         # ou --react / --vue
cd meu-projeto && krx start
```
`krx update` (ou `go run main.go update`) atualiza o `core/` pelo GitHub sem quebrar a aplicação: compila e testa
os apps antes e depois e, se algo falhar, desfaz sozinho (`--dry-run` mostra o que mudaria);
`krx start` = `go run main.go` (sobe o servidor); `krx startapp blog` = `go run main.go startapp blog`; qualquer
`krx <comando>` = `go run main.go <comando>`.
O código do krx fica em `cmd/krx` (módulo próprio, sem dependências).


## PRINCÍPIOS
- SSR-first
- Event-driven architecture
- Realtime automático e invisível
- Security centralizada
- Dev foca apenas na lógica


## CORE MODULES

### Bootstrap
Inicializa o framework: env, settings, db, cache, router, realtime, csrf, security headers.
Registra `GET /health` automaticamente (200 "ok", sem tocar banco/cache) — pronto para o
`HEALTHCHECK` do Docker ou probe de liveness de qualquer orquestrador.

### Environment
Leitura de `.env` com suporte a comentários inline. Variáveis do OS têm prioridade.

### Settings
Configurações tipadas lidas do ambiente. Debug ligado automaticamente com `APP_ENV=development`.

### Router
Multiplexador HTTP com tipos de path (`<id:int>`, `<slug:str>`, `<uid:uuid>`, `<resto:path>`),
resolução de URLs por nome, middleware global e por rota, e interceptação de 404/405.

### Render
Renderização SSR com herança de templates Django-like, hot reload em dev, sync.Pool de buffers,
ContextProcessors e injeção automática de WebSocket.

### Templates
Herança via `{% extends %}`, blocos com `{% block %}`, inclusão com `{% include %}`.
Funções globais: `{{ AppName }}`, `{{ Version }}`, `{{ Env }}`, `{{ Addr }}`, `{{ GoVersion }}`, `{{ url "nome" }}`, `{{ csrf_token }}`, `{{ statics "app" "path/arquivo.css" }}`.
`statics` gera a URL com `?v=<hash do conteúdo>` (cache busting); os estáticos saem com gzip (`.gz` pré-comprimido ou cache em memória).
`{{ vite "app" "src/app.tsx" }}` gera as tags do build do Vite (ou do servidor de desenvolvimento, com hot reload).
Fragmentos: `render.For(app).Fragment(ctx, tmpl, bloco, data)` e `render.PartialBlock` renderizam só um bloco da página.

### Frontend (React ou Vue — opcional)
`core/inertia`: adaptador do protocolo Inertia.js v3 — páginas em React ou Vue com rotas, validação,
autenticação e permissões no Go, sem API. `startapp <nome> --react|--vue` gera o app com Vite pronto.
Erros e flash num cookie assinado (sem sessão), props lazy/opcionais/paralelas, versão dos assets pelo
manifest do Vite e página inicial compatível com a CSP estrita. Apps sem a flag não mudam nem pagam nada.

### Middleware
Recovery (panic), MaxBodySize, AllowedHosts, CORS, SecureHeaders (production, CSP configurável via `CSP_POLICY` no `.env` ou por rota com `CSPOverride`), RequireLogin (SSR), RequireVerifiedEmail, RequireAuth (JWT), RateLimit (por IP, IPv6 agrupado por /64, memória limitada), LocalhostOnly, compressão gzip.
Timeouts do servidor configuráveis (`SERVER_*_TIMEOUT`) e prazo por rota (`ctx.SetWriteDeadline`).

### Security / CSRF
CSRF automático em POST/PUT/PATCH/DELETE via cookie + field hidden ou header `X-CSRF-Token` (ou `X-XSRF-TOKEN`, usado pelo Inertia/axios),
mais checagem de origem (`Sec-Fetch-Site`/`Origin`, `http.CrossOriginProtection`).

### Security / Session
Sessões em memória ou Redis (`SESSION_DRIVER=redis` — sobrevivem a deploy e valem entre réplicas), TTL, cookie `HttpOnly + SameSite=Strict`. Sessões anônimas têm cota própria e não expulsam as de usuários logados.

### Security / Auth
Model `auth.User` com hash Argon2id+pepper, Login/Logout por sessão, tokens assinados para APIs (revogação em memória ou Redis; trocar a senha invalida os tokens do usuário).
Campo de login escolhido no `.env`: `AUTH_LOGIN_FIELD=username` (padrão) ou `email`; sem a variável, vale a tag `kyrux:"login"` do model.
`Email *string` — opcional quando não é o campo de login; permite `NULL` sem violar índice `UNIQUE`.
Recuperação de senha e verificação de e-mail por links assinados (sem tabela de tokens): o link de nova senha
é de uso único e trocar a senha encerra as sessões do usuário (`Store.DeleteForKey`).

### Security / Crypton
Argon2id para senhas, AES-256-GCM para campos sensíveis, HMAC-SHA256 para assinaturas.
Rotação de pepper e de chave de cifra por id (`PASSWORD_PEPPERS`, `FIELD_ENCRYPTION_KEYS`, comando `rotatekeys`);
chaves derivadas por finalidade a partir do `SECRET_KEY`.

### Security / Captcha
Desafio visual próprio (`core/security/captcha`) — código numérico distorcido
renderizado como PNG (fonte bitmap 5x7 própria, sem `golang.org/x/image` nem
nenhuma dependência de terceiros), validado por cookie assinado de uso único (`captcha.Store`) —
sem criar sessão, então flood de imagens não afeta o login.
Zero conta em serviço externo (Google reCAPTCHA, hCaptcha), zero chave de API.

### ORM
Query builder fluente com generics: Where/OrWhere/WhereIn, Join/LeftJoin (filtro por
relação), Prefetch (carregamento relacionado sem N+1), OrderBy múltiplo, Distinct,
Exists/Count/Sum/Avg/Min/Max, First/Last, GetOrCreate/UpdateOrCreate, CreateAll (bulk),
Each (streaming), hash/encrypt automático, autonow, paginação (com e sem COUNT),
transações (`FromTx`/`CreateTx`), multi-tenant por schema. Busca full-text nativa
(`Search`, campo `kyrux:"fts"`) em Postgres/MySQL/SQLite — sem fallback fake em LIKE.
`context.Context` em tudo (`Ctx`, `*Context`, `DB_QUERY_TIMEOUT`), relações com `With`
(tag `rel:`), `Upsert`, `Save` com lock otimista (`kyrux:"version"`), `Increment`/`Decrement`,
`Pluck`, `Chunk`, réplica de leitura (`DB_READ_DSN`). Dialetos: Postgres, MySQL, SQLite,
SQL Server e Oracle.

### Database
Wrapper de `database/sql` com pool configurado, multi-conexão nomeada, transações e schema por conexão.
Log de queries lentas (`DB_SLOW_QUERY_MS`); em development, o Debug Dashboard mostra queries recentes, as mais lentas e alertas de N+1.

### Migrations
Arquivos `.sql` numerados em `database/migrations/` com seções `up` e `-- down`.
Autodetector: tabelas novas viram `CREATE TABLE`; campos novos em models existentes
viram `ALTER TABLE ADD COLUMN`; remoções são apenas sugeridas (comentadas).
Rastreamento via tabela `kyrux_migrations`. `removemigration all` executa o down antes de remover o registro.

### Cache
Chave/valor com TTL — memória (GC automático, teto de entradas) ou Redis
(`CACHE_DRIVER=redis`, compartilhado entre réplicas; valores serializados em JSON).

### EventBus
Pub/sub assíncrono num pool fixo de workers com fila (`EVENTS_WORKERS`/`EVENTS_QUEUE`; fila cheia → backpressure), fire-and-forget, com recover.

### Queue
Fila de tarefas em background: pool de workers, retry com backoff e drenagem
no shutdown. Diferente do EventBus, cada tarefa é processada por UM worker.
Memória (por processo) ou Redis (`QUEUE_DRIVER=redis`, lista compartilhada
entre réplicas via LPUSH/BRPOP). Encadeamento (`fw.Queue.Chain`) e registro de
tarefas falhas com `Retry`/`RetryAll`/`Forget` e os comandos `queue:*`.

### Validação, formulários e upload
`core/validation`: regras no estilo `required|email|min:3`, incluindo CPF/CNPJ
e `unique`/`exists` no banco. No `Context`, `Form`/`Input`/`Bind`/`Validate`
e `File`/`SaveFile` para upload.

### Permissões
`core/security/authz`: gates (`authz.Define`) e policies por model
(`authz.RegisterPolicy`), middleware `authz.Can("acao")`. Nega por padrão.

### Agendador
`fw.Schedule`: tarefas por cron ou atalhos (`DailyAt`, `Every`…), com
`WithoutOverlapping`, `OnOneServer` (Redis) e `Timeout`.

### Comandos, seeders e factories
Comandos do projeto com `console.Register` (`makecommand`), seeders
(`makeseeder`, `seed`) e factories com Faker pt-BR (`core/factory`).

### Storage
`fw.Storage`: disco local (preso à pasta via `os.Root`) e S3 com a mesma API
(`Put`, `Get`, `Exists`, `Delete`, `List`, `URL`).

### i18n
`core/i18n`: traduções em `locales/*.json`, plural, idioma por `?lang=`,
cookie ou `Accept-Language`, funções `t`/`tc`/`locale` nos templates.

### Log
`fw.Log` (slog): canais stdout, stderr, single, daily (com retenção) e stack;
nível e formato (text/json) pelo `.env`.

### Cliente HTTP
`core/httpclient`: URL base, timeout, token, retries com backoff (só em
métodos idempotentes), JSON, clientes nomeados no `.env` e `Fake` para testes.

### Tarefas concorrentes
`core/task`: `All`, `Both`, `Three` e `Map` (com limite) — rodam funções ao mesmo tempo, o primeiro erro
cancela as outras e `panic` vira erro.

### Testes
`core/kyruxtest`: cliente em memória com cookies e CSRF automáticos,
asserções (`AssertOK`, `AssertSee`, `AssertJSON`…), `LoginAs`, SQLite
descartável e `Boot` com `.env` de teste.

### Mail
Serviço de e-mail de primeira classe (`fw.Mail`), igual `fw.DB`/`fw.Cache`/`fw.Queue`
— conectado automaticamente no boot a partir de `MAIL_*` no `.env`, sobre
`core/adapters/smtp` (STARTTLS ou SMTPS/465 automático). Com `QUEUE_ENABLED=true`,
`fw.Mail.Send()` enfileira em `fw.Queue` e devolve na hora em vez de bloquear o
caller esperando a sessão SMTP (`core/mail.Queued` — pool de workers, retry com
backoff, drenagem no shutdown, tudo herdado da Queue). `fw.Mail` fica `nil` se
não configurado ou o servidor estiver inacessível no boot — sem fallback fake,
igual ao `fw.DB`.

### MongoDB
Client dedicado (`core/nosql/mongo`) — fora do ORM relacional de propósito:
documentos BSON não têm tabela/coluna/JOIN, então não fingimos portabilidade
dentro do `Query[T]`. `CollectionOf[T]` dá generics + CRUD idiomático
(Find/FindOne/UpdateOne/DeleteMany/Count) sobre o driver oficial. **Não é
importado por `core/bootstrap`** — só entra no binário (~3,5 MB) se você
mesmo importar o pacote, mesma filosofia dos drivers relacionais.

### Redis (NoSQL de propósito geral)
Client dedicado (`core/nosql/redis`) — diferente de `fw.Cache`/`fw.Queue`
(que já usam Redis, mas só como KV+TTL e fila): expõe hash, lista, conjunto,
conjunto ordenado e pub/sub de verdade. Também não é importado por
`core/bootstrap` — mas se seu projeto já usa Cache/Queue com driver redis, o
`go-redis` já está no binário, então usar este pacote não pesa a mais.

### Cassandra
Client dedicado (`core/nosql/cassandra`) — CQL só filtra eficientemente por
partition key (sem JOIN, sem WHERE arbitrário sem `ALLOW FILTERING`), então
`Exec`/`SelectMap`/`Select[T]` refletem essa restrição real em vez de
fingir um SQL completo. Não importado por `core/bootstrap`.

### Elasticsearch
Client dedicado (`core/nosql/elasticsearch`) — motor de busca/documentos:
Query DSL em JSON, sem JOIN, sem transações, busca em quase tempo real
(`Index[T].Refresh()` força ver gravações recentes, use com moderação fora
de testes). `IndexOf[T]` dá Put/Get/Search/Count/Delete idiomáticos sobre o
driver oficial. Não importado por `core/bootstrap`.

### DynamoDB
Client dedicado (`core/nosql/dynamodb`) — sem linguagem de query: `Get`
exige a chave primária exata, `Query` filtra pela partition key, `Scan`
varre a tabela inteira (caro, evite). SDK oficial da AWS é uma dependência
pesada de verdade — medido: **~5,4 MB (~20%)** no binário quando o client é
efetivamente usado. Não importado por `core/bootstrap`.

### Core (fundação modular) — experimental
`kyrux/core` — camada adicional (não substitui `bootstrap`/`Framework`) pra
registrar e orquestrar módulos plugáveis: `Module` (Init/Configure/
Start/Shutdown), Registry com hot-plug via `init()`, Container de DI nomeado
(múltiplas instâncias do mesmo tipo coexistindo, ex: dois Postgres) e
Lifecycle síncrono e ordenado, publicando eventos no `core/events.Bus`
existente. Provado com **15 adapters reais**, todos testados de ponta a
ponta contra infraestrutura de verdade (nunca mock do próprio código):
cache em memória, Postgres, API REST/GraphQL/gRPC/SOAP (cliente+servidor),
Kafka/RabbitMQ/NATS, storage S3/MinIO, OAuth2, e-mail via SMTP (STARTTLS ou
TLS implícito/SMTPS na porta 465, detectado automaticamente)/SendGrid/SES,
métricas Prometheus e tracing OpenTelemetry. Sugar
direto em `core.X` (`core.Cache.Memory()`, `core.Database.SQL.Postgres()`,
`core.API.REST()`/`.SOAPClient()`, `core.Auth.OAuth2()`,
`core.Mail.SMTP()`) só onde a dependência é grátis; o resto (GraphQL, gRPC,
filas, S3, SendGrid, SES, Prometheus, OpenTelemetry) ativa via
`core.UseModule` genérico, importando só quem realmente vai usar. Ver
seção 28 do `USE.md`.

### Realtime
WebSocket invisível — atualiza DOM sem JS manual via `fw.Realtime.Replace/Append/Prepend/Remove`
(broadcast global) e variantes `*For` com escopo de sessão para conteúdo por usuário.
`fw.Realtime.Event(nome, data)` dispara `kyrux:<nome>` no `window` — para avisar React, Vue ou JS comum.
Ping/pong automático e reconexão com backoff no cliente.
Com `REALTIME_DRIVER=redis`, as atualizações passam por pub/sub e chegam aos clientes de todas as réplicas.

### Admin
Painel de administração opt-in por model (`admin.Register[T]`) — um site só
para todos os apps, mas nada aparece nele sem registro explícito. Layout no
mesmo estilo da página de boas-vindas. Acesso exige `IsStaff`/`IsAdmin`,
cacheado na sessão por até 5s (revogação leva até esse tempo, não é mais
instantânea — troca deliberada por performance); hash nunca é exibido; CSRF e brute-force
protegidos pelos mesmos mecanismos globais do framework. Sem nenhum banco
configurado, cria sozinho um SQLite local em `database/` (só em development —
nunca em produção) e já gera as tabelas necessárias. `ADMIN_SUPERUSER_USERNAME`/
`ADMIN_SUPERUSER_PASSWORD` no `.env` criam o superusuário inicial no boot, se
ainda não existir ninguém com esse login — nunca redefinem a senha de uma
conta já existente.

### Errors
Páginas de erro customizáveis. Debug page com stack trace em desenvolvimento.

### CLI
Scaffolding, migrations, gerenciamento de usuários, seeders, agendador, fila e
comandos do próprio projeto via `go run main.go <comando>`.
`krx` (`cmd/krx`): cria projetos (`krx new`, `krx install`), atualiza o framework
(`krx update`, `krx rollback`) e repassa os comandos do projeto.


## COMANDOS CLI

```bash
go run main.go startapp <nome>      # cria estrutura de app em apps/<nome>/
go run main.go startapp <nome> --react   # app com páginas React (Inertia + Vite); --vue para Vue
go run main.go removeapp <nome>     # remove app e desfaz registro (com confirmação)
go run main.go makemigrations       # gera SQL a partir dos models (apps/*/models/ + auth)
go run main.go migrate              # aplica migrations pendentes em database/migrations/
go run main.go createsuperuser      # cria usuário is_admin + is_staff interativamente
go run main.go createuser           # cria usuário comum interativamente
go run main.go removemigration 0003        # remove migration do disco
go run main.go removemigration 0003 all    # executa down, remove do banco e do disco
go run main.go benchmark            # roda os testes de performance e salva o resultado em benchmark/
go run main.go makecommand <app> <nome>    # cria um comando de terminal do projeto
go run main.go makeseeder <app> <nome>     # cria um seeder
go run main.go seed [nome...]              # roda os seeders
go run main.go schedule:list | schedule:run <nome> | schedule:work
go run main.go queue:failed | queue:retry <id|all> | queue:forget <id> | queue:flush
go run main.go help                        # lista tudo, inclusive os comandos do projeto
```


## VARIÁVEIS DE AMBIENTE (.env)

```env
# ── Ambiente ──────────────────────────────────────────────────────
APP_ENV=development          # development | production

# ── Servidor ──────────────────────────────────────────────────────
SERVER_HOST=0.0.0.0          # bind — veja a nota abaixo antes de abrir no navegador
SERVER_PORT=8000
SERVER_WORKERS=4             # omitir → runtime.NumCPU()

# ── Hosts permitidos (ignorado em development) ────────────────────
ALLOWED_HOSTS=meusite.com.br,www.meusite.com.br

# ── Banco de dados ────────────────────────────────────────────────
# Cada bloco DB_NAME define um banco. O primeiro é o padrão (Use()).
DB_NAME=principal
DB_ENABLED=true
DB_DRIVER=postgres           # postgres | pgx | mysql | sqlite | sqlserver | oracle
DB_DSN=postgres://user:pass@localhost:5432/db?sslmode=disable

# DB_NAME=secundario         # adicione quantos blocos precisar
# DB_ENABLED=true
# DB_DRIVER=postgres
# DB_DSN=postgres://user:pass@localhost:5432/outro?sslmode=disable

# ── Cache ─────────────────────────────────────────────────────────
CACHE_ENABLED=false
CACHE_DRIVER=memory          # memory | redis
CACHE_ADDR=localhost:6379
# CACHE_PASSWORD=            # AUTH do redis (requirepass) — só com CACHE_DRIVER=redis

# ── Queue (fila de tarefas em background) ─────────────────────────
QUEUE_ENABLED=false
QUEUE_DRIVER=memory          # memory | redis
QUEUE_ADDR=localhost:6379
# QUEUE_PASSWORD=            # AUTH do redis (requirepass) — só com QUEUE_DRIVER=redis
QUEUE_WORKERS=4

# ── Admin (painel opt-in por model — precisa de admin.Register[T] no código)
ADMIN_ENABLED=false
ADMIN_PATH=/admin/

# Opcional — cria o superusuário inicial no boot, se ainda não existir
# ninguém com esse login (não redefine senha de conta já existente)
# ADMIN_SUPERUSER_USERNAME=admin
# ADMIN_SUPERUSER_PASSWORD=troque-esta-senha-provisoria

# ── Mail (fw.Mail) ─────────────────────────────────────────────────
MAIL_ENABLED=false
MAIL_HOST=smtp.exemplo.com.br
MAIL_PORT=587                # 465 = SMTPS (TLS implícito) automático; outra porta = STARTTLS
MAIL_USER=no-reply@exemplo.com.br
MAIL_PASSWORD=troque-esta-senha
# Com QUEUE_ENABLED=true acima, o envio fica assíncrono (core/mail.Queued)

# ── Segurança (obrigatórios em production) ────────────────────────
SECRET_KEY=sua-chave-secreta-forte-aqui     # mínimo 32 chars
SESSION_TTL=3600                            # segundos

# Pepper para hash Argon2id — nunca armazenar no banco
# Gere com: openssl rand -base64 32
PASSWORD_PEPPER=seu-pepper-forte-aqui

# Chave AES-256-GCM para campos kyrux:"encrypt" — nunca armazenar no banco
# Gere com: openssl rand -base64 32
FIELD_ENCRYPTION_KEY=sua-chave-de-criptografia-forte-aqui

# Content-Security-Policy padrão (opcional) — vazia usa o DefaultCSP embutido
# CSP_POLICY=default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:

# ── Idioma, log e storage (opcionais) ─────────────────────────────
APP_LOCALE=pt-BR
LOG_CHANNEL=stdout           # stdout, stderr, single, daily, stack (LOG_STACK=stdout,daily)
LOG_LEVEL=info               # debug, info, warn, error
LOG_FORMAT=text              # text ou json
STORAGE_DISK=local
STORAGE_LOCAL_ROOT=medias
# HTTP_<NOME>_URL / _TIMEOUT / _TOKEN / _RETRIES — clientes HTTP nomeados

# ── Runtime (opcional) ────────────────────────────────────────────
RUNTIME_GOGC=75              # GC percentage (padrão Go: 100)
RUNTIME_GOMEMLIMIT=512MiB    # teto de memória do GC (KiB/MiB/GiB ou bytes)
```

> Em produção: `SECRET_KEY`, `PASSWORD_PEPPER`, `FIELD_ENCRYPTION_KEY` e `ALLOWED_HOSTS` são **obrigatórios**
> — o servidor recusa iniciar sem eles.

> **`SERVER_HOST=0.0.0.0` é o endereço de *bind*, não de acesso.** Ele diz ao
> servidor para escutar em todas as interfaces de rede da máquina — não é um
> endereço real para o qual um navegador consiga se conectar. Para acessar
> localmente, use sempre `http://127.0.0.1:PORTA` ou `http://localhost:PORTA`.
> Digitar `http://0.0.0.0:PORTA` no navegador resulta em `ERR_CONNECTION_REFUSED`.
>
> | Endereço | O que é | Uso |
> |---|---|---|
> | `0.0.0.0` | Curinga "todas as interfaces" | Só para `SERVER_HOST` (bind) |
> | `127.0.0.1` | Loopback — esta máquina, sempre existente | Acessar localmente |
> | `localhost` | Nome que resolve para `127.0.0.1` (ou `::1`) | Acessar localmente |
>
> O Kyrux já traduz isso sozinho nas mensagens que imprime (console, welcome
> page, debug dashboard) — mostram `127.0.0.1`, nunca `0.0.0.0` — mas isso não
> muda o bind real, que continua em todas as interfaces.


## TAGS DOS MODELS (kyrux)

```go
type Produto struct {
    ID        int64     `kyrux:"pk"`
    Nome      string    `kyrux:"size:200"`
    Slug      string    `kyrux:"size:200,unique"`
    Preco     float64   `kyrux:"default:0"`
    Ativo     bool      `kyrux:"default:true"`
    CriadoEm time.Time `kyrux:"column:criado_em,default:NOW()"`
}

type Cliente struct {
    ID   int64  `kyrux:"pk"`
    CPF  string `kyrux:"size:14,encrypt"` // AES-256-GCM: cifrado no banco, decifrado na leitura
    Pin  string `kyrux:"hash"`            // Argon2id: hash na escrita, nunca revertido
}
```

| Tag | Descrição |
|---|---|
| `pk` | Chave primária. Ignorado no INSERT, preenchido após criação. |
| `column:nome` | Override do nome da coluna (padrão: snake_case do campo). |
| `size:N` | VARCHAR(N) na migration. |
| `unique` | CREATE UNIQUE INDEX na migration. |
| `default:valor` | Valor SQL default quando o campo for zero (`NOW()`, `true`, `0`, `''`, etc.). |
| `hash` | Auto-hash Argon2id+pepper na escrita (Create/Update). Nunca revertido. |
| `encrypt` | Auto-cifra AES-256-GCM na escrita, decifra na leitura. Requer `FIELD_ENCRYPTION_KEY`. |
| `login` | Marca o campo de login do `auth.User`. Apenas um campo. Imutável após o primeiro migrate. |
| `autonow` | `CURRENT_TIMESTAMP` automático em todo Update (ex: `updated_at`). Também preenche no INSERT se zerado. |
| `fk:tabela` | `REFERENCES tabela(id)` + índice na migration. A tabela referenciada deve existir antes. |
| `softdelete` | Em `DeletedAt *time.Time` (ou `sql.NullTime`): `Delete` marca a data, consultas ignoram as marcadas; `WithTrashed`/`OnlyTrashed`/`Restore`/`ForceDelete`. |
| `rel:coluna` | Relação pertence-a (`*R`) ou tem-muitos (`[]R`), carregada com `.With("Campo")`. |
| `m2m:pivo[:local:outro]` | Muitos-para-muitos (`[]R`) via tabela pivô; `orm.Relate(db, &m, "Campo").Attach/Detach/Sync`. |
| `morph:nome` | Polimórfica (`[]R`): R tem `nome_type` e `nome_id`. |
| `fts` | Busca full-text nativa via `Query.Search()`. Migration gera índice GIN (Postgres), `FULLTEXT` (MySQL) ou tabela virtual FTS5 + triggers (SQLite). Outros drivers: erro, sem fallback em LIKE. |


## DRIVERS DE BANCO SUPORTADOS

| Driver | Módulo Go | Observação |
|---|---|---|
| `postgres` | `github.com/lib/pq` | |
| `pgx` | `github.com/jackc/pgx/v5/stdlib` | Mais moderno, mas ~15-25% mais lento que `postgres` via `database/sql` (medido) |
| `mysql` | `github.com/go-sql-driver/mysql` | Também MariaDB |
| `sqlite` | `modernc.org/sqlite` | Sem CGO |
| `sqlite3` | `github.com/mattn/go-sqlite3` | Requer CGO |
| `sqlserver` | `github.com/microsoft/go-mssqldb` | |
| `oracle` | `github.com/sijms/go-ora/v2` | Puro Go |

Importe o driver com blank identifier em `main.go`:
```go
import _ "github.com/lib/pq"
```

> `modernc.org/sqlite` é sempre uma dependência do framework, mesmo sem
> importá-lo — é usado internamente pelo fallback do Admin (veja acima),
> nunca em conexões que você mesmo configura. Para usar SQLite como seu
> próprio `DB_DRIVER`, o import acima continua sendo sua responsabilidade
> (torna explícito no seu `main.go` que o projeto depende dele).


## FLUXO DO SISTEMA
```
Request → Recovery → AllowedHosts → CSRF → Middleware da rota → Router → View
  → ORM / SQL raw / Cache / EventBus / Realtime
  → Render (SSR + injeção WebSocket + hot reload em dev)
  → Response
```

## FLUXO DE DESENVOLVIMENTO
```
.go alterado       → Air detecta → recompila → reinicia servidor
.html/.css/.js     → hotreload detecta → SSE → browser recarrega sem reload manual
```


## PERFORMANCE (ab · 100 conexões · keep-alive · i5-1235U · Go 1.26.2)

```
GET /ping/         (estático)    127.474 req/s    0,784 ms    0 erros
GET /usuarios/42/  (path param)  126.454 req/s    0,791 ms    0 erros
GET /busca/?q=...  (query str)   109.302 req/s    0,915 ms    0 erros
500 conexões       (pico)         99.110 req/s    5,045 ms    0 erros
```

Percentis (P50/P90/P95/P99/P100): 0,89 / 1,34 / 1,72 / 2,44 / 6,36 ms.
Zero falhas em 200.000 requisições totais.

> Números de uma medição pontual (hardware/carga da máquina influenciam o
> resultado) — trate como ordem de grandeza, não benchmark oficial. Para
> números reproduzíveis no seu próprio hardware: `go run main.go benchmark`
> (roda as 3 camadas de teste do framework e salva o resultado em `benchmark/`).


## CONCEITO CHAVE
Kyrux representa execução no "momento certo" (Kairos),
onde eventos dirigem a atualização do sistema em tempo real.


## LICENÇA
MIT License com cláusula de atribuição obrigatória.
Qualquer projeto que utilize o Kyrux deve incluir créditos visíveis ao framework.
Veja o arquivo LICENSE para detalhes.
