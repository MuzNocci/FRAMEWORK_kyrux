package factory

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Faker gera dados falsos plausíveis (pt-BR). Seguro para uso concorrente.
type Faker struct {
	mu  sync.Mutex
	rnd *rand.Rand
	seq atomic.Int64 // garante e-mails/usernames únicos dentro do processo
}

// NewFaker cria um Faker com semente fixa — mesma semente, mesma sequência.
func NewFaker(seed uint64) *Faker {
	return &Faker{rnd: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))}
}

var (
	defMu    sync.Mutex
	defFaker = &Faker{rnd: rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 7))}
)

// Default devolve o Faker padrão (semente aleatória, ou a de Seed).
func Default() *Faker {
	defMu.Lock()
	defer defMu.Unlock()
	return defFaker
}

// Seed troca o Faker padrão por um de semente fixa.
func Seed(n uint64) {
	defMu.Lock()
	defFaker = NewFaker(n)
	defMu.Unlock()
}

func (f *Faker) intn(n int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rnd.IntN(n)
}

func (f *Faker) float() float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rnd.Float64()
}

// Pick devolve um dos valores, ao acaso.
func Pick[T any](f *Faker, opts ...T) T { return opts[f.intn(len(opts))] }

var (
	firstNames = []string{"Ana", "Maria", "Juliana", "Beatriz", "Camila", "Fernanda", "Larissa", "Patrícia", "Aline", "Bruna",
		"João", "Pedro", "Lucas", "Gabriel", "Rafael", "Gustavo", "Felipe", "Mateus", "Bruno", "Thiago", "Carlos", "Luana", "Sofia", "Helena", "Davi"}
	lastNames = []string{"Silva", "Santos", "Oliveira", "Souza", "Rodrigues", "Ferreira", "Alves", "Pereira", "Lima", "Gomes",
		"Costa", "Ribeiro", "Martins", "Carvalho", "Almeida", "Lopes", "Soares", "Fernandes", "Vieira", "Barbosa", "Rocha", "Dias", "Nascimento"}
	cities = []struct{ city, uf string }{{"São Paulo", "SP"}, {"Rio de Janeiro", "RJ"}, {"Belo Horizonte", "MG"}, {"Curitiba", "PR"},
		{"Porto Alegre", "RS"}, {"Salvador", "BA"}, {"Recife", "PE"}, {"Fortaleza", "CE"}, {"Brasília", "DF"}, {"Goiânia", "GO"},
		{"Campinas", "SP"}, {"Florianópolis", "SC"}, {"Manaus", "AM"}, {"Belém", "PA"}, {"Vitória", "ES"}}
	streets = []string{"Rua das Flores", "Avenida Brasil", "Rua XV de Novembro", "Rua São José", "Avenida Paulista",
		"Rua Sete de Setembro", "Rua Tiradentes", "Avenida Getúlio Vargas", "Rua das Acácias", "Rua Santos Dumont"}
	domains = []string{"exemplo.com", "exemplo.com.br", "teste.dev", "email.test"}
	words   = strings.Fields(`lorem ipsum dolor sit amet consectetur adipiscing elit sed do eiusmod tempor incididunt ut labore
		et dolore magna aliqua enim ad minim veniam quis nostrud exercitation ullamco laboris nisi aliquip ex ea commodo consequat
		duis aute irure in reprehenderit voluptate velit esse cillum fugiat nulla pariatur excepteur sint occaecat cupidatat non
		proident sunt culpa qui officia deserunt mollit anim id est laborum`)
)

func (f *Faker) FirstName() string { return Pick(f, firstNames...) }
func (f *Faker) LastName() string  { return Pick(f, lastNames...) }

// Name devolve nome e sobrenome.
func (f *Faker) Name() string { return f.FirstName() + " " + f.LastName() }

// Username devolve um login único no processo (ex: ana.silva42).
func (f *Faker) Username() string {
	return fmt.Sprintf("%s.%s%d", ascii(f.FirstName()), ascii(f.LastName()), f.seq.Add(1))
}

// Email devolve um e-mail único no processo, em domínio de teste.
func (f *Faker) Email() string { return f.Username() + "@" + Pick(f, domains...) }

// Word, Words, Sentence e Paragraph geram texto de preenchimento.
func (f *Faker) Word() string { return Pick(f, words...) }
func (f *Faker) Words(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = f.Word()
	}
	return strings.Join(out, " ")
}
func (f *Faker) Sentence() string {
	s := f.Words(6 + f.intn(8))
	return strings.ToUpper(s[:1]) + s[1:] + "."
}
func (f *Faker) Paragraph() string {
	out := make([]string, 3+f.intn(3))
	for i := range out {
		out[i] = f.Sentence()
	}
	return strings.Join(out, " ")
}

// Slug devolve palavras ligadas por hífen.
func (f *Faker) Slug() string { return strings.ReplaceAll(f.Words(3), " ", "-") }

// Int devolve um inteiro em [min, max].
func (f *Faker) Int(min, max int) int { return min + f.intn(max-min+1) }

// Float devolve um número em [min, max] com dec casas decimais.
func (f *Faker) Float(min, max float64, dec int) float64 {
	v := min + f.float()*(max-min)
	p := 1.0
	for i := 0; i < dec; i++ {
		p *= 10
	}
	return float64(int64(v*p+0.5)) / p
}

// Bool devolve verdadeiro com probabilidade de 50%.
func (f *Faker) Bool() bool { return f.intn(2) == 1 }

// Chance devolve verdadeiro com probabilidade pct (0–100).
func (f *Faker) Chance(pct int) bool { return f.intn(100) < pct }

// Date devolve um instante entre from e to.
func (f *Faker) Date(from, to time.Time) time.Time {
	span := to.Sub(from)
	if span <= 0 {
		return from
	}
	return from.Add(time.Duration(f.float() * float64(span))).Truncate(time.Second)
}

// Past e Future: até um ano atrás / à frente.
func (f *Faker) Past() time.Time   { n := time.Now(); return f.Date(n.AddDate(-1, 0, 0), n) }
func (f *Faker) Future() time.Time { n := time.Now(); return f.Date(n, n.AddDate(1, 0, 0)) }

// UUID devolve um UUID v4.
func (f *Faker) UUID() string {
	b := make([]byte, 16)
	for i := range b {
		b[i] = byte(f.intn(256))
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (f *Faker) digits(n int) []int {
	d := make([]int, n)
	for i := range d {
		d[i] = f.intn(10)
	}
	return d
}

// CPF devolve um CPF válido formatado (000.000.000-00).
func (f *Faker) CPF() string {
	d := f.digits(9)
	for _, n := range []int{9, 10} {
		sum := 0
		for i := 0; i < n; i++ {
			sum += d[i] * (n + 1 - i)
		}
		d = append(d, sum*10%11%10)
	}
	return fmt.Sprintf("%d%d%d.%d%d%d.%d%d%d-%d%d", d[0], d[1], d[2], d[3], d[4], d[5], d[6], d[7], d[8], d[9], d[10])
}

// CNPJ devolve um CNPJ válido formatado (00.000.000/0001-00).
func (f *Faker) CNPJ() string {
	d := append(f.digits(8), 0, 0, 0, 1)
	for _, w := range [][]int{{5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}, {6, 5, 4, 3, 2, 9, 8, 7, 6, 5, 4, 3, 2}} {
		sum := 0
		for i, x := range w {
			sum += d[i] * x
		}
		dv := sum % 11
		if dv < 2 {
			dv = 0
		} else {
			dv = 11 - dv
		}
		d = append(d, dv)
	}
	return fmt.Sprintf("%d%d.%d%d%d.%d%d%d/%d%d%d%d-%d%d", d[0], d[1], d[2], d[3], d[4], d[5], d[6], d[7], d[8], d[9], d[10], d[11], d[12], d[13])
}

// Phone devolve um celular no formato (11) 9XXXX-XXXX.
func (f *Faker) Phone() string {
	return fmt.Sprintf("(%d) 9%04d-%04d", f.Int(11, 99), f.intn(10000), f.intn(10000))
}

// CEP devolve um CEP no formato 00000-000.
func (f *Faker) CEP() string { return fmt.Sprintf("%05d-%03d", f.intn(100000), f.intn(1000)) }

// City e State (UF) vêm de pares coerentes; Address é rua e número.
func (f *Faker) City() string    { return cities[f.intn(len(cities))].city }
func (f *Faker) State() string   { return cities[f.intn(len(cities))].uf }
func (f *Faker) Address() string { return fmt.Sprintf("%s, %d", Pick(f, streets...), f.Int(1, 3000)) }

// ascii remove acentos e deixa minúsculas (para usernames/e-mails).
func ascii(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}
