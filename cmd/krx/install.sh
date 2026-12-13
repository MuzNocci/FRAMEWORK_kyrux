#!/bin/sh
# Instala o krx, a CLI do Kyrux Framework.
#
#   curl -fsSL https://framework.kyrux.com.br/install.sh | sh
#
# Requer o Go 1.26.2+ (o mesmo que os projetos Kyrux usam). O krx é
# instalado com "go install" em $(go env GOBIN) ou $(go env GOPATH)/bin.
set -eu

MOD="github.com/MuzNocci/FRAMEWORK_kyrux/cmd/krx"
VERSION="${KRX_VERSION:-latest}"

if ! command -v go >/dev/null 2>&1; then
	echo "krx: o Go não está instalado. Instale o Go 1.26.2+ em https://go.dev/dl/ e rode de novo." >&2
	exit 1
fi

gover=$(go env GOVERSION | sed 's/^go//; s/[^0-9.].*$//')
major=$(echo "$gover" | cut -d. -f1)
minor=$(echo "$gover" | cut -d. -f2)
if [ "${major:-0}" -lt 1 ] || { [ "$major" -eq 1 ] && [ "${minor:-0}" -lt 26 ]; }; then
	echo "krx: o Kyrux precisa do Go 1.26.2+; encontrei o $gover. Atualize em https://go.dev/dl/" >&2
	exit 1
fi

echo "instalando o krx ($VERSION)..."
go install "$MOD@$VERSION"

bin=$(go env GOBIN)
if [ -z "$bin" ]; then
	bin="$(go env GOPATH | cut -d: -f1)/bin"
fi

echo "✓ krx instalado em $bin/krx"
case ":$PATH:" in
*":$bin:"*) ;;
*)
	echo
	echo "  $bin não está no PATH. Adicione ao ~/.bashrc ou ~/.zshrc:"
	echo "    export PATH=\"\$PATH:$bin\""
	;;
esac
echo
echo "comece com:"
echo "  krx new meu-projeto            # ou: krx new meu-projeto --react | --vue"
