package settings

import (
	"kyrux/core/environment"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type Settings struct {
	InstalledApps []string
	App           AppSettings
	Server        ServerSettings
	Database      DatabaseSettings   // primeiro banco (atalho para Databases[0])
	Databases     []DatabaseSettings // todos os bancos configurados
	Cache         CacheSettings
	Queue         QueueSettings
	Mail          MailSettings
	Realtime      RealtimeSettings
	Events        EventsSettings
	Admin         AdminSettings
	Security      SecuritySettings
	Log           LogSettings
	Storage       StorageSettings
}

// LogSettings: LOG_CHANNEL (stdout, stderr, single, daily, stack),
// LOG_STACK (canais do stack, separados por vírgula), LOG_LEVEL, LOG_FORMAT
// (text, json), LOG_PATH e LOG_DAYS (retenção do daily). Ver core/logger.
type LogSettings struct {
	Channel string
	Stack   []string
	Level   string
	Format  string
	Path    string
	Days    int
}

// StorageSettings: STORAGE_DISK (disco padrão, "local"), STORAGE_LOCAL_ROOT
// (pasta, padrão "medias") e STORAGE_LOCAL_URL (URL pública, padrão
// "/medias"). Ver core/storage.
type StorageSettings struct {
	Disk      string
	LocalRoot string
	LocalURL  string
}

type AppSettings struct {
	Name    string
	Version string
	Debug   bool
	Env     string

	// URL é a origem canônica do site (ex: "https://meusite.com.br", sem
	// barra final), lida de APP_URL no .env. Fica à disposição dos apps
	// para montar URLs absolutas (sitemap, e-mails, links compartilhados).
	// Vazia se APP_URL não estiver definida.
	URL string

	// Timezone é o nome IANA (ex: "America/Sao_Paulo") usado pelo admin
	// pra EXIBIR timestamps automáticos (created_at/updated_at, histórico)
	// convertidos do UTC gravado no banco — não afeta o que é gravado
	// (colunas TIMESTAMPTZ guardam o instante absoluto, fuso-independente).
	// Padrão "UTC" se APP_TIMEZONE não estiver definida. Resolvido em
	// bootstrap.Init via time.LoadLocation — nome inválido cai pra UTC
	// com um aviso no log, nunca derruba o boot.
	Timezone string

	// Locale é o idioma padrão das traduções (APP_LOCALE, padrão "pt-BR").
	// Ver core/i18n.
	Locale string
}

type ServerSettings struct {
	Host    string
	Port    string
	Workers int

	// Prazos do http.Server, configuráveis por SERVER_READ_TIMEOUT,
	// SERVER_WRITE_TIMEOUT e SERVER_IDLE_TIMEOUT (ex: "15s", "2m" ou segundos).
	// WriteTimeout 0 = sem prazo (padrão em development, por causa do SSE do
	// hot reload). Para uma rota longa específica, prefira
	// ctx.SetWriteDeadline em vez de aumentar o global.
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	IdleTimeout  time.Duration
}

type RealtimeSettings struct {
	Driver   string // memory | redis (REALTIME_DRIVER)
	Addr     string // REALTIME_REDIS_ADDR (padrão: o de SESSION_REDIS_ADDR/CACHE_ADDR)
	Password string // REALTIME_REDIS_PASSWORD
	Channel  string // REALTIME_REDIS_CHANNEL (padrão kyrux:realtime)
}

type EventsSettings struct {
	Workers int // EVENTS_WORKERS (padrão 64)
	Queue   int // EVENTS_QUEUE (padrão 10000)
}

type DatabaseSettings struct {
	Name    string
	Enabled bool
	Driver  string
	DSN     string
	// ReadDSN é a réplica de leitura (DB_READ_DSN, opcional): o ORM manda as
	// leituras fora de transação para ela.
	ReadDSN string
}

type CacheSettings struct {
	Enabled  bool
	Driver   string
	Addr     string
	Password string // usado apenas com CACHE_DRIVER=redis; vazio = sem AUTH
}

type QueueSettings struct {
	Enabled  bool
	Driver   string // memory | redis
	Addr     string // endereço do broker quando driver != memory
	Password string // usado apenas com QUEUE_DRIVER=redis; vazio = sem AUTH
	Workers  int
}

type MailSettings struct {
	Enabled bool
	Host    string
	Port    string // padrão "587" (STARTTLS); "465" usa TLS implícito automaticamente
	// User é o remetente/login SMTP — aceita tanto o endereço puro quanto o
	// formato "Nome <email>" (ex: "Kyrux <no-reply@kyrux.com.br>"), usado
	// como está no cabeçalho From: das mensagens. Pra autenticação (AUTH
	// PLAIN), o adapter SMTP extrai só o endereço — ver
	// core/adapters/smtp.envelopeAddress.
	User     string
	Password string
}

type AdminSettings struct {
	Enabled bool
	Path    string // ex: "/admin/" — sempre com barra final

	// SuperuserUsername/SuperuserPassword criam o superusuário inicial no
	// boot, se ainda não existir ninguém com esse login — vazio desativa o
	// recurso. Nunca redefinem a senha de uma conta já existente (ver
	// auth.EnsureSuperuser).
	SuperuserUsername string
	SuperuserPassword string
}

type SecuritySettings struct {
	SecretKey     string
	SessionTTL    int
	AllowedHost   []string
	Pepper        string
	EncryptionKey string
	LoginField    string // AUTH_LOGIN_FIELD: username | email; vazio = tag kyrux:"login"
	TrustedProxy  string // header de IP real do cliente (ex: X-Forwarded-For); vazio = sem proxy
	CSPPolicy     string // Content-Security-Policy padrão; vazio = usa secmiddleware.DefaultCSP

	// Rotação: "id:valor,id:valor", o primeiro é o atual. Quando definidas,
	// têm prioridade sobre PASSWORD_PEPPER / FIELD_ENCRYPTION_KEY (que
	// correspondem ao id "1").
	Peppers        string // PASSWORD_PEPPERS
	EncryptionKeys string // FIELD_ENCRYPTION_KEYS

	// Sessões: memory (padrão) | redis. Com redis, sessões e revogação de
	// tokens valem em todas as réplicas e sobrevivem a restarts.
	SessionDriver        string // SESSION_DRIVER
	SessionRedisAddr     string // SESSION_REDIS_ADDR (padrão: CACHE_ADDR)
	SessionRedisPassword string // SESSION_REDIS_PASSWORD (padrão: CACHE_PASSWORD)
}

// InstalledApps é preenchido pelo core/apps/installed.go do projeto via init().
var InstalledApps []string

func intOr(s string, fallback int) int {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return fallback
}

func parseHosts(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	hosts := make([]string, 0, len(parts))
	for _, p := range parts {
		if h := strings.TrimSpace(p); h != "" {
			hosts = append(hosts, h)
		}
	}
	return hosts
}

func loadDatabases() []DatabaseSettings {
	blocks := environment.GetBlocks("DB_NAME")
	if len(blocks) == 0 {
		return nil
	}
	dbs := make([]DatabaseSettings, 0, len(blocks))
	for _, b := range blocks {
		dbs = append(dbs, DatabaseSettings{
			Name:    b["DB_NAME"],
			Enabled: strings.EqualFold(b["DB_ENABLED"], "true"),
			Driver:  orDefault(b["DB_DRIVER"], "postgres"),
			DSN:     b["DB_DSN"],
			ReadDSN: b["DB_READ_DSN"],
		})
	}
	return dbs
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// durationOr lê "15s"/"2m" ou um número de segundos; "0" vale 0 (sem prazo).
func durationOr(s string, fallback time.Duration) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	if n, err := strconv.Atoi(s); err == nil && n >= 0 {
		return time.Duration(n) * time.Second
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return d
	}
	return fallback
}

// writeTimeoutDefault: 10s em produção; sem prazo em development (o SSE do
// hot reload precisa de conexão longa).
func writeTimeoutDefault(env string) time.Duration {
	if env == "development" {
		return 0
	}
	return 10 * time.Second
}

func orDefault(s, fallback string) string {
	if s != "" {
		return s
	}
	return fallback
}

func Load() *Settings {
	env := environment.GetOr("APP_ENV", "production")
	databases := loadDatabases()

	s := &Settings{
		InstalledApps: InstalledApps,
		App: AppSettings{
			Name:     "KYRUX",
			Version:  "0.7.52 (Beta)",
			Env:      env,
			Debug:    env == "development",
			URL:      strings.TrimSuffix(environment.Get("APP_URL"), "/"),
			Timezone: environment.GetOr("APP_TIMEZONE", "UTC"),
			Locale:   environment.GetOr("APP_LOCALE", "pt-BR"),
		},
		Server: ServerSettings{
			Host:         environment.GetOr("SERVER_HOST", "127.0.0.1"),
			Port:         environment.GetOr("SERVER_PORT", "8000"),
			Workers:      intOr(environment.Get("SERVER_WORKERS"), runtime.NumCPU()),
			ReadTimeout:  durationOr(environment.Get("SERVER_READ_TIMEOUT"), 15*time.Second),
			WriteTimeout: durationOr(environment.Get("SERVER_WRITE_TIMEOUT"), writeTimeoutDefault(env)),
			IdleTimeout:  durationOr(environment.Get("SERVER_IDLE_TIMEOUT"), 120*time.Second),
		},
		Realtime: RealtimeSettings{
			Driver:   environment.GetOr("REALTIME_DRIVER", "memory"),
			Addr:     firstNonEmpty(environment.Get("REALTIME_REDIS_ADDR"), environment.Get("SESSION_REDIS_ADDR"), environment.Get("CACHE_ADDR")),
			Password: firstNonEmpty(environment.Get("REALTIME_REDIS_PASSWORD"), environment.Get("SESSION_REDIS_PASSWORD"), environment.Get("CACHE_PASSWORD")),
			Channel:  environment.Get("REALTIME_REDIS_CHANNEL"),
		},
		Events: EventsSettings{
			Workers: intOr(environment.Get("EVENTS_WORKERS"), 64),
			Queue:   intOr(environment.Get("EVENTS_QUEUE"), 10_000),
		},
		Databases: databases,
		Cache: CacheSettings{
			Enabled:  environment.GetOr("CACHE_ENABLED", "false") == "true",
			Driver:   environment.Get("CACHE_DRIVER"),
			Addr:     environment.Get("CACHE_ADDR"),
			Password: environment.Get("CACHE_PASSWORD"),
		},
		Queue: QueueSettings{
			Enabled:  environment.GetOr("QUEUE_ENABLED", "false") == "true",
			Driver:   environment.GetOr("QUEUE_DRIVER", "memory"),
			Addr:     environment.Get("QUEUE_ADDR"),
			Password: environment.Get("QUEUE_PASSWORD"),
			Workers:  intOr(environment.Get("QUEUE_WORKERS"), 4),
		},
		Mail: MailSettings{
			Enabled:  environment.GetOr("MAIL_ENABLED", "false") == "true",
			Host:     environment.Get("MAIL_HOST"),
			Port:     environment.GetOr("MAIL_PORT", "587"),
			User:     environment.Get("MAIL_USER"),
			Password: environment.Get("MAIL_PASSWORD"),
		},
		Admin: AdminSettings{
			Enabled:           environment.GetOr("ADMIN_ENABLED", "false") == "true",
			Path:              environment.GetOr("ADMIN_PATH", "/admin/"),
			SuperuserUsername: environment.Get("ADMIN_SUPERUSER_USERNAME"),
			SuperuserPassword: environment.Get("ADMIN_SUPERUSER_PASSWORD"),
		},
		Security: SecuritySettings{
			SecretKey:     environment.GetOr("SECRET_KEY", "change-me"),
			SessionTTL:    intOr(environment.Get("SESSION_TTL"), 3600),
			AllowedHost:   parseHosts(environment.Get("ALLOWED_HOSTS")),
			Pepper:        environment.Get("PASSWORD_PEPPER"),
			EncryptionKey: environment.Get("FIELD_ENCRYPTION_KEY"),
			LoginField:    environment.Get("AUTH_LOGIN_FIELD"),
			TrustedProxy:  environment.Get("TRUSTED_PROXY_HEADER"),
			CSPPolicy:     environment.Get("CSP_POLICY"),

			Peppers:              environment.Get("PASSWORD_PEPPERS"),
			EncryptionKeys:       environment.Get("FIELD_ENCRYPTION_KEYS"),
			SessionDriver:        environment.GetOr("SESSION_DRIVER", "memory"),
			SessionRedisAddr:     firstNonEmpty(environment.Get("SESSION_REDIS_ADDR"), environment.Get("CACHE_ADDR")),
			SessionRedisPassword: firstNonEmpty(environment.Get("SESSION_REDIS_PASSWORD"), environment.Get("CACHE_PASSWORD")),
		},
	}

	if len(databases) > 0 {
		s.Database = databases[0]
	}

	s.Log = LogSettings{
		Channel: environment.GetOr("LOG_CHANNEL", "stdout"),
		Stack:   parseHosts(environment.Get("LOG_STACK")),
		Level:   environment.GetOr("LOG_LEVEL", "info"),
		Format:  environment.GetOr("LOG_FORMAT", "text"),
		Path:    environment.GetOr("LOG_PATH", "storage/logs/kyrux.log"),
		Days:    intOr(environment.Get("LOG_DAYS"), 14),
	}
	s.Storage = StorageSettings{
		Disk:      environment.GetOr("STORAGE_DISK", "local"),
		LocalRoot: environment.GetOr("STORAGE_LOCAL_ROOT", "medias"),
		LocalURL:  environment.GetOr("STORAGE_LOCAL_URL", "/medias"),
	}

	return s
}
