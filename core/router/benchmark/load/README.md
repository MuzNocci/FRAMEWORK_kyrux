# Teste de carga (wrk / k6)

Os benchmarks em `core/router/benchmark/` rodam sem rede. Para medir o
servidor de verdade (TCP, Postgres, sessão, middlewares de produção), suba a
aplicação e rode carga externa contra ela.

## 1. Subir a aplicação

```sh
# .env com ENVIRONMENT=production, DB_ENABLED=true e o banco real
go build -o /tmp/kyrux-app . && /tmp/kyrux-app
```

Use uma rota que faça query + template, como uma página real. A rota `/` do
app `initial` só renderiza template; para medir com banco, crie uma listagem no
seu app (ex.: `GET /produtos/` com `orm.FromDB[...]().Limit(20).All()`).

## 2. wrk

```sh
wrk -t4 -c64 -d30s --latency http://127.0.0.1:8080/produtos/
```

## 3. k6

```sh
BASE_URL=http://127.0.0.1:8080 PATH_UNDER_TEST=/produtos/ k6 run core/router/benchmark/load/k6.js
```

O script falha (exit ≠ 0) se p95 > 200 ms ou se mais de 1% das requisições
der erro: dá para usar como gate de deploy.

## Comparando com outros frameworks

Para a comparação valer, rode tudo **na mesma máquina, com o mesmo banco e os
mesmos dados**, e a mesma rota (mesma query, mesmo HTML) em cada framework
(Goravel, Gin+GORM etc.). Compare p50/p95/p99 e req/s, não só a média.
Throughput de router puro (`TestThroughputRouter`) não serve para essa
comparação: lá o banco e o template não entram.

## Regressão entre commits (benchstat)

```sh
go install golang.org/x/perf/cmd/benchstat@latest
git stash; go test ./core/router/benchmark/ -run='^$' -bench=. -count=10 > old.txt
git stash pop; go test ./core/router/benchmark/ -run='^$' -bench=. -count=10 > new.txt
benchstat old.txt new.txt
```
