package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
)

// ── startapp <nome> --react | --vue ──────────────────────────────────────────
//
// Gera um app cujas páginas são componentes React ou Vue servidos pelo
// adaptador Inertia (core/inertia), com o build do Vite em statics/build e o
// helper {{ vite }} no template raiz. O frontend é opcional: sem a flag, o
// startapp continua gerando o app com html/template de sempre.

const airConfig = "core/air/.air.toml"

// parseStartAppFlags lê as flags depois do nome do app.
func parseStartAppFlags(flags []string) (frontend string, err error) {
	for _, f := range flags {
		switch f {
		case "--react", "--vue":
			if frontend != "" {
				return "", fmt.Errorf("use só uma das flags --react ou --vue")
			}
			frontend = strings.TrimPrefix(f, "--")
		default:
			return "", fmt.Errorf("flag desconhecida: %s (use --react ou --vue)", f)
		}
	}
	return frontend, nil
}

var validAppName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func startFrontendApp(name, frontend string) error {
	base := filepath.Join("apps", name)
	if _, err := os.Stat(base); err == nil {
		return fmt.Errorf("app '%s' já existe em %s", name, base)
	}

	entry := "src/app.tsx"
	if frontend == "vue" {
		entry = "src/app.ts"
	}
	data := struct{ Name, Entry, Frontend string }{name, entry, frontend}

	files := []struct{ path, content string }{
		{"routes.go", feRoutesTpl},
		{"views/views.go", feViewsTpl},
		{"models/models.go", modelsTpl},
		{"templates/app.html", feRootViewTpl},
		{".gitignore", feGitignoreTpl},
		{"frontend/tsconfig.json", feTsconfigTpl},
		{"frontend/src/app.css", feCSSTpl},
	}
	if frontend == "react" {
		files = append(files, []struct{ path, content string }{
			{"frontend/package.json", reactPackageTpl},
			{"frontend/vite.config.ts", feViteConfigTpl},
			{"frontend/src/app.tsx", reactAppTpl},
			{"frontend/src/pages/Home.tsx", reactHomeTpl},
		}...)
	} else {
		files = append(files, []struct{ path, content string }{
			{"frontend/package.json", vuePackageTpl},
			{"frontend/vite.config.ts", feViteConfigTpl},
			{"frontend/src/app.ts", vueAppTpl},
			{"frontend/src/env.d.ts", vueEnvTpl},
			{"frontend/src/pages/Home.vue", vueHomeTpl},
		}...)
	}

	for _, f := range files {
		p := filepath.Join(base, filepath.FromSlash(f.path))
		if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
			return fmt.Errorf("criar diretório %s: %w", filepath.Dir(p), err)
		}
		if err := writeTemplateDelims(p, f.content, data); err != nil {
			_ = os.RemoveAll(base) // não deixa um app pela metade
			return err
		}
	}

	if err := addToInstalled(name); err != nil {
		return fmt.Errorf("atualizar %s: %w", installedFile, err)
	}
	if err := airExclude(filepath.ToSlash(filepath.Join(base, "frontend")), true); err != nil {
		fmt.Fprintf(os.Stderr, "aviso: não foi possível atualizar %s: %v\n", airConfig, err)
	}

	label := map[string]string{"react": "React", "vue": "Vue"}[frontend]
	fmt.Printf("app '%s' (%s + Inertia) criado em %s\n\n", name, label, base)
	fmt.Println("próximos passos:")
	fmt.Printf("  cd %s/frontend && npm install\n", base)
	fmt.Println("  npm run dev     # desenvolvimento, com hot reload (DEBUG=true)")
	fmt.Println("  npm run build   # gera statics/build para produção")
	fmt.Printf("\ne abra http://localhost:8000/%s/\n", name)
	return nil
}

// writeTemplateDelims é writeTemplate com delimitadores [[ ]]: os arquivos do
// frontend (JSX, Vue, templates do Kyrux) usam {{ }} no próprio conteúdo.
func writeTemplateDelims(path, content string, data any) error {
	tpl, err := template.New("").Delims("[[", "]]").Funcs(template.FuncMap{"title": title}).Parse(content)
	if err != nil {
		return fmt.Errorf("parse template %s: %w", path, err)
	}
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("criar arquivo %s: %w", path, err)
	}
	defer f.Close()
	return tpl.Execute(f, data)
}

var reAirExclude = regexp.MustCompile(`(?m)^(\s*exclude_dir\s*=\s*\[)([^\]]*)\]`)

// airExclude acrescenta (ou tira) um diretório do exclude_dir do Air, para que
// node_modules e o código do frontend não reiniciem o servidor Go.
func airExclude(dir string, add bool) error {
	b, err := os.ReadFile(airConfig)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	m := reAirExclude.FindSubmatchIndex(b)
	if m == nil {
		return nil
	}
	var items []string
	found := false
	for _, it := range strings.Split(string(b[m[4]:m[5]]), ",") {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		if strings.Trim(it, `"`) == dir {
			found = true
			if !add {
				continue
			}
		}
		items = append(items, it)
	}
	if add == found {
		return nil // já está como deveria
	}
	if add {
		items = append(items, `"`+dir+`"`)
	}
	out := string(b[:m[0]]) + string(b[m[2]:m[3]]) + strings.Join(items, ", ") + "]" + string(b[m[1]:])
	return os.WriteFile(airConfig, []byte(out), 0600)
}

// ── templates ────────────────────────────────────────────────────────────────

var feRoutesTpl = `package [[.Name]]

import (
	"kyrux/apps/[[.Name]]/views"
	"kyrux/core/bootstrap"
	"kyrux/core/router"
)

func init() {
	bootstrap.RegisterApp("[[.Name]]", Register)
}

func Register(r *router.Router, fw *bootstrap.Framework) {
	in := views.Inertia(fw)
	router.Include(r, []router.URLPattern{
		// in.Middleware: versão dos assets (409 após um novo build) e 303
		// depois de PUT/PATCH/DELETE, como o protocolo do Inertia pede.
		router.Group("/[[.Name]]", []router.URLPattern{
			router.Get("/", views.Home(in), "[[.Name]]_home"),
			router.Post("/contato/", views.Contato, "[[.Name]]_contato"),
		}, in.Middleware),
	})
}
`

var feViewsTpl = `package views

import (
	"kyrux/core/bootstrap"
	"kyrux/core/inertia"
	"kyrux/core/router"
	"time"
)

// Inertia cria o adaptador do app. Share entrega props a todas as páginas.
func Inertia(fw *bootstrap.Framework) *inertia.Inertia {
	return inertia.New(inertia.Config{App: "[[.Name]]"}).
		Share(func(ctx *router.Context) inertia.Props {
			return inertia.Props{"app": fw.Settings.App.Name}
		})
}

// Home renderiza o componente frontend/src/pages/Home.[[if eq .Frontend "vue"]]vue[[else]]tsx[[end]].
func Home(in *inertia.Inertia) router.HandlerFunc {
	return func(ctx *router.Context) {
		in.Render(ctx, "Home", inertia.Props{
			"mensagem": "Seu app [[if eq .Frontend "vue"]]Vue[[else]]React[[end]] está rodando no Kyrux.",
			// função: só roda quando a prop é enviada — numa recarga parcial
			// (router.reload({ only: ["agora"] })) as outras nem são calculadas.
			"agora": func() any { return time.Now().Format("15:04:05") },
		})
	}
}

type ContatoForm struct {
	Nome  string ` + "`" + `form:"nome" json:"nome" validate:"required|min:2" label:"Nome"` + "`" + `
	Email string ` + "`" + `form:"email" json:"email" validate:"required|email" label:"E-mail"` + "`" + `
}

// Contato valida o formulário. Com erro, volta para a página com os erros
// (form.errors no frontend); sem erro, redireciona com uma mensagem flash.
func Contato(ctx *router.Context) {
	var f ContatoForm
	if errs := ctx.Validate(&f); errs != nil {
		inertia.BackWithErrors(ctx, errs, "/[[.Name]]/")
		return
	}
	inertia.Flash(ctx, "success", "Obrigado, "+f.Nome+"! Recebemos o seu contato.")
	inertia.Redirect(ctx, "/[[.Name]]/")
}
`

var feRootViewTpl = `<!DOCTYPE html>
<html lang="pt-BR">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>{{ .page.Component }} | [[.Name]]</title>
<link rel="icon" type="image/png" href="/kyrux/statics/kyrux_icon.png">
{{ vite "[[.Name]]" "[[.Entry]]" }}
</head>
<body>
{{ .inertia }}
</body>
</html>
`

var feGitignoreTpl = `frontend/node_modules/
statics/build/hot
`

var feViteConfigTpl = `import { defineConfig, type Plugin } from "vite";
import [[if eq .Frontend "vue"]]vue from "@vitejs/plugin-vue"[[else]]react from "@vitejs/plugin-react"[[end]];
import fs from "node:fs";
import { fileURLToPath } from "node:url";

const port = 5173;
const buildDir = fileURLToPath(new URL("../statics/build", import.meta.url));
const hotFile = buildDir + "/hot";

// Com "npm run dev", grava statics/build/hot com o endereço deste servidor:
// o {{ vite }} do Kyrux (com DEBUG=true) passa a carregar os módulos daqui,
// com hot reload. O arquivo some quando o servidor para.
function kyruxHot(): Plugin {
  return {
    name: "kyrux-hot",
    apply: "serve",
    configureServer(server) {
      server.httpServer?.once("listening", () => {
        fs.mkdirSync(buildDir, { recursive: true });
        fs.writeFileSync(hotFile, "http://localhost:" + port);
      });
      const clean = () => fs.rmSync(hotFile, { force: true });
      process.on("exit", clean);
      for (const sig of ["SIGINT", "SIGTERM", "SIGHUP"]) {
        process.on(sig, () => process.exit());
      }
    },
  };
}

export default defineConfig(({ command }) => ({
  plugins: [
    [[if eq .Frontend "vue"]]vue()[[else]]react()[[end]],
    kyruxHot(),
  ],
  // em produção os arquivos são servidos pelo Kyrux em /statics/[[.Name]]/build/
  base: command === "build" ? "/statics/[[.Name]]/build/" : "/",
  server: { port, strictPort: true, origin: "http://localhost:" + port },
  build: {
    outDir: buildDir,
    emptyOutDir: true,
    manifest: true,
    rollupOptions: { input: "[[.Entry]]" },
  },
}));
`

var feTsconfigTpl = `{
  "compilerOptions": {
    "target": "ES2022",
    "module": "ESNext",
    "moduleResolution": "bundler",
    "lib": ["ES2022", "DOM", "DOM.Iterable"],[[if eq .Frontend "react"]]
    "jsx": "react-jsx",[[end]]
    "strict": true,
    "noEmit": true,
    "skipLibCheck": true,
    "isolatedModules": true,
    "types": ["vite/client"]
  },
  "include": ["src"]
}
`

var feCSSTpl = `*,*::before,*::after{box-sizing:border-box;margin:0;padding:0}
:root{--accent:#00ACD7;--accent-dark:#00758D;--bg:#0D1117;--surface:#161B22;--border:#1E2A38;--text:#E6EDF3;--muted:#8B949E;--danger:#F85149;--ok:#3FB950}
body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;background:var(--bg);color:var(--text);min-height:100vh;display:flex;align-items:center;justify-content:center;padding:2rem}
main{width:100%;max-width:440px;display:flex;flex-direction:column;gap:1.1rem}
h1{font-size:1.6rem;letter-spacing:-.02em}
p{color:var(--muted);line-height:1.6}
.card{background:var(--surface);border:1px solid var(--border);border-radius:10px;padding:1.2rem;display:flex;flex-direction:column;gap:.75rem}
label{font-size:.8rem;color:var(--muted);display:flex;flex-direction:column;gap:.3rem}
input{background:var(--bg);border:1px solid var(--border);border-radius:6px;color:var(--text);padding:.55rem .7rem;font:inherit}
input:focus{outline:none;border-color:var(--accent)}
button{background:var(--accent);border:0;border-radius:6px;color:#fff;font:inherit;font-weight:600;padding:.6rem;cursor:pointer}
button:hover{background:var(--accent-dark)}
button:disabled{opacity:.6;cursor:wait}
button.ghost{background:transparent;border:1px solid var(--border);color:var(--muted)}
.erro{color:var(--danger);font-size:.78rem}
.flash{border:1px solid var(--ok);color:var(--ok);border-radius:8px;padding:.6rem .8rem;font-size:.85rem}
`

var reactPackageTpl = `{
  "name": "[[.Name]]-frontend",
  "private": true,
  "type": "module",
  "scripts": {
    "dev": "vite",
    "build": "vite build",
    "typecheck": "tsc --noEmit"
  },
  "dependencies": {
    "@inertiajs/react": "^3.11.0",
    "react": "^19.3.1",
    "react-dom": "^19.3.1"
  },
  "devDependencies": {
    "@types/react": "^19.3.3",
    "@types/react-dom": "^19.3.0",
    "@vitejs/plugin-react": "^6.3.1",
    "typescript": "^5.9.3",
    "vite": "^8.4.2"
  }
}
`

var reactAppTpl = `import { createInertiaApp } from "@inertiajs/react";
import type { ComponentType } from "react";
import { createRoot } from "react-dom/client";
import "./app.css";

// Cada página vira um chunk próprio: o navegador só baixa a que abrir.
const pages = import.meta.glob<{ default: ComponentType<any> }>("./pages/**/*.tsx");

createInertiaApp({
  resolve: (name) => {
    const page = pages["./pages/" + name + ".tsx"];
    if (!page) throw new Error("Página não encontrada: " + name);
    return page().then((m) => m.default);
  },
  setup({ el, App, props }) {
    createRoot(el).render(<App {...props} />);
  },
});
`

var reactHomeTpl = `import { Head, router, useForm, usePage } from "@inertiajs/react";
import { useEffect, type FormEvent } from "react";

type Props = { app: string; mensagem: string; agora: string };

export default function Home({ app, mensagem, agora }: Props) {
  // flash vem em page.flash (não nas props): some do histórico do navegador.
  const flash = usePage().flash as Record<string, string>;
  const form = useForm({ nome: "", email: "" });

  // Recarga parcial: só a prop "agora" é recalculada no servidor.
  const atualizar = () => router.reload({ only: ["agora"] });

  // Com o realtime ligado, fw.Realtime.Event("atualizar", nil) no Go
  // dispara o evento "kyrux:atualizar" em todas as abas abertas.
  useEffect(() => {
    window.addEventListener("kyrux:atualizar", atualizar);
    return () => window.removeEventListener("kyrux:atualizar", atualizar);
  }, []);

  const enviar = (e: FormEvent) => {
    e.preventDefault();
    form.post("/[[.Name]]/contato/", { preserveScroll: true, onSuccess: () => form.reset() });
  };

  return (
    <main>
      <Head title="Início" />
      <h1>{app}</h1>
      <p>{mensagem}</p>
      <p>
        Hora no servidor: <strong>{agora}</strong>
      </p>
      <button className="ghost" onClick={atualizar}>
        Atualizar só a hora
      </button>

      {flash?.success && <div className="flash">{flash.success}</div>}

      <form className="card" onSubmit={enviar}>
        <label>
          Nome
          <input value={form.data.nome} onChange={(e) => form.setData("nome", e.target.value)} />
          {form.errors.nome && <span className="erro">{form.errors.nome}</span>}
        </label>
        <label>
          E-mail
          <input value={form.data.email} onChange={(e) => form.setData("email", e.target.value)} />
          {form.errors.email && <span className="erro">{form.errors.email}</span>}
        </label>
        <button disabled={form.processing}>Enviar</button>
      </form>
    </main>
  );
}
`

var vuePackageTpl = `{
  "name": "[[.Name]]-frontend",
  "private": true,
  "type": "module",
  "scripts": {
    "dev": "vite",
    "build": "vite build"
  },
  "dependencies": {
    "@inertiajs/vue3": "^3.11.0",
    "vue": "^3.5.47"
  },
  "devDependencies": {
    "@vitejs/plugin-vue": "^6.1.1",
    "typescript": "^5.9.3",
    "vite": "^8.4.2"
  }
}
`

var vueAppTpl = `import { createInertiaApp } from "@inertiajs/vue3";
import { createApp, h, type DefineComponent } from "vue";
import "./app.css";

// Cada página vira um chunk próprio: o navegador só baixa a que abrir.
const pages = import.meta.glob<DefineComponent>("./pages/**/*.vue");

createInertiaApp({
  resolve: (name) => {
    const page = pages["./pages/" + name + ".vue"];
    if (!page) throw new Error("Página não encontrada: " + name);
    return page();
  },
  setup({ el, App, props, plugin }) {
    createApp({ render: () => h(App, props) }).use(plugin).mount(el);
  },
});
`

var vueEnvTpl = `/// <reference types="vite/client" />

declare module "*.vue" {
  import type { DefineComponent } from "vue";
  const component: DefineComponent;
  export default component;
}
`

var vueHomeTpl = `<script setup lang="ts">
import { Head, router, useForm, usePage } from "@inertiajs/vue3";
import { computed, onMounted, onUnmounted } from "vue";

defineProps<{ app: string; mensagem: string; agora: string }>();

const page = usePage();
// flash vem em page.flash (não nas props): some do histórico do navegador.
const flash = computed(() => page.flash as Record<string, string>);
const form = useForm({ nome: "", email: "" });

// Recarga parcial: só a prop "agora" é recalculada no servidor.
const atualizar = () => router.reload({ only: ["agora"] });

// Com o realtime ligado, fw.Realtime.Event("atualizar", nil) no Go
// dispara o evento "kyrux:atualizar" em todas as abas abertas.
onMounted(() => window.addEventListener("kyrux:atualizar", atualizar));
onUnmounted(() => window.removeEventListener("kyrux:atualizar", atualizar));

const enviar = () =>
  form.post("/[[.Name]]/contato/", { preserveScroll: true, onSuccess: () => form.reset() });
</script>

<template>
  <main>
    <Head title="Início" />
    <h1>{{ app }}</h1>
    <p>{{ mensagem }}</p>
    <p>Hora no servidor: <strong>{{ agora }}</strong></p>
    <button class="ghost" @click="atualizar">Atualizar só a hora</button>

    <div v-if="flash.success" class="flash">{{ flash.success }}</div>

    <form class="card" @submit.prevent="enviar">
      <label>
        Nome
        <input v-model="form.nome" />
        <span v-if="form.errors.nome" class="erro">{{ form.errors.nome }}</span>
      </label>
      <label>
        E-mail
        <input v-model="form.email" />
        <span v-if="form.errors.email" class="erro">{{ form.errors.email }}</span>
      </label>
      <button :disabled="form.processing">Enviar</button>
    </form>
  </main>
</template>
`
