package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/cwlog"
	"ledger-backend/internal/middleware"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/alerts"
	"ledger-backend/internal/module/brainjogger"
	"ledger-backend/internal/module/budgets"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/dashboard"
	"ledger-backend/internal/module/debts"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/insights"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/portfolio"
	"ledger-backend/internal/module/profile"
	"ledger-backend/internal/module/purge"
	"ledger-backend/internal/module/raw_transactions"
	"ledger-backend/internal/module/snapshots"
	"ledger-backend/internal/module/statements"
	"ledger-backend/internal/module/stocks"
	"ledger-backend/internal/module/transactions"
	"ledger-backend/internal/module/vehicles"
	"ledger-backend/internal/module/vendors"
	"ledger-backend/internal/module/views"
	"ledger-backend/internal/nim"
)

// people is the list of name prefixes from PEOPLE (default "ME"), upper-cased.
func people() []string {
	var out []string
	for _, n := range strings.Split(envOr("PEOPLE", "ME"), ",") {
		if n = strings.ToUpper(strings.TrimSpace(n)); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func mustEnv(k string) string {
	v := os.Getenv(k)
	if v == "" {
		fatalf("missing env var %s", k)
	}
	return v
}

func check(err error) {
	if err != nil {
		fatalf("%v", err)
	}
}

// fatalf is log.Fatalf that gets the message to CloudWatch before exiting.
func fatalf(format string, args ...any) {
	log.Printf(format, args...)
	cwlog.Flush()
	os.Exit(1)
}

func main() {
	_ = godotenv.Load(".env") // real env vars win; missing file is fine
	// Logs also go to this CloudWatch group when it is set. First, so that startup failures get there.
	check(cwlog.Setup(context.Background(), os.Getenv("CLOUDWATCH_LOG_GROUP")))
	// A deploy or Ctrl-C stops the process; send the buffered events before it goes.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		log.Printf("stopping: %v", <-stop)
		cwlog.Flush()
		os.Exit(0)
	}()
	model := mustEnv("GEMINI_MODEL") // gemini-3.1-flash-lite: 15 requests/min, 500/day, 250K tokens/min on the free tier
	port := mustEnv("PORT")
	// One budget for connecting every user's cluster and building their services (index creation); slow Atlas links need more than 10s.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Gemini (OpenAI-compatible endpoint) does both jobs: parsing messages into transactions and the dashboard chat.
	// Each job has its own client, so a parsing backlog never makes the chat side wait for a pacing slot.
	const geminiURL = "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions"
	key := mustEnv("GEMINI_API_KEY")
	chatLLM := nim.New(geminiURL, key, model)
	parseLLM := nim.New(geminiURL, key, model)
	parseLLM.MinGap = nim.GapFromEnv("GEMINI_MIN_GAP_SECONDS")
	// Message parsing runs on Krutrim instead when KRUTRIM_API_KEY is set.
	if k := os.Getenv("KRUTRIM_API_KEY"); k != "" {
		parseLLM = nim.New("https://cloud.olakrutrim.com/v1/chat/completions", k, envOr("KRUTRIM_MODEL", "Meta-Llama-3.3-70B-Instruct"))
		parseLLM.MinGap = nim.GapFromEnv("KRUTRIM_MIN_GAP_SECONDS")
	}
	yahooURL := os.Getenv("YAHOO_CHART_URL")
	if yahooURL == "" {
		yahooURL = "https://query1.finance.yahoo.com/v8/finance/chart"
	}
	// Vehicle papers and photos; without S3_BUCKET the garage works but file uploads answer 503.
	store, err := vehicles.NewStore(ctx, os.Getenv("S3_BUCKET"))
	check(err)

	// Every user gets their own cluster, database, services and background jobs; the API key picks which one answers.
	// PEOPLE is a comma-separated list of names (default ME). A person is on when <NAME>_SECRET is set, and then needs <NAME>_MONGODB_URI, _MONGODB_DB and _HOLDER (_PARSE_HINT is optional).
	var users []user
	for _, p := range people() {
		if os.Getenv(p+"_SECRET") != "" {
			users = append(users, user{strings.ToLower(p), os.Getenv(p + "_SECRET"), mustEnv(p + "_MONGODB_URI"), mustEnv(p + "_MONGODB_DB"), mustEnv(p + "_HOLDER"), os.Getenv(p + "_PARSE_HINT")})
		}
	}
	if len(users) == 0 {
		fatalf("set <NAME>_SECRET (default name ME) with its MONGODB_URI / MONGODB_DB / HOLDER; see .env.example")
	}
	seenName, seenKey := map[string]bool{}, map[string]bool{}
	var tenants []middleware.Tenant
	for _, u := range users {
		if u.Name == "" || u.APISecret == "" || u.MongoURI == "" || u.DB == "" || u.Holder == "" || seenName[u.Name] || seenKey[u.APISecret] {
			fatalf("%q needs its own secret, mongodb_uri, db and holder (two people cannot share a secret)", u.Name)
		}
		seenName[u.Name], seenKey[u.APISecret] = true, true
		client, err := mongo.Connect(options.Client().ApplyURI(u.MongoURI).SetMonitor(cwlog.Mongo(u.Name)))
		check(err)
		check(client.Ping(ctx, nil))
		tenants = append(tenants, middleware.Tenant{Key: u.APISecret, Handler: cwlog.Tag(u.Name, build(ctx, client.Database(u.DB), u, chatLLM, parseLLM, store, yahooURL))})
	}

	// Every endpoint lives under /finance/api, e.g. /finance/api/transactions.
	root := http.NewServeMux()
	root.Handle("/finance/api/", http.StripPrefix("/finance/api", middleware.ByKey(tenants)))

	log.Printf("listening on :%s for %d user(s)", port, len(users))
	fatalf("%v", http.ListenAndServe(":"+port, cwlog.Requests(root)))
}

// user is one person's slice of the app: a cluster and database of their own and the key that reaches it.
// Holder is the name on their bank accounts (so own-account moves read as transfers); ParseHint is optional extra SMS-parsing rules.
type user struct{ Name, APISecret, MongoURI, DB, Holder, ParseHint string }

// build wires every module over one user's database and returns their API.
func build(ctx context.Context, db *mongo.Database, u user, chatLLM, parseLLM *nim.Client, store *vehicles.Store, yahooURL string) http.Handler {
	// The slowest pages answer from memory for a short while. Any write through the API or a newly parsed transaction empties it.
	cache := middleware.NewCache(45*time.Second, "/dashboard", "/dashboard/daily", "/dashboard/networth", "/insights", "/insights/patterns")
	apiKey := middleware.APIKey(u.APISecret)
	auth := func(h http.Handler) http.Handler { return apiKey(cache.Wrap(h)) } // the key is checked before the cache is read
	jobs := cwlog.WithUser(context.Background(), u.Name)                       // labels the background jobs' log events
	rawSvc := raw_transactions.NewService(db)
	catSvc, err := categories.NewService(ctx, db)
	check(err)
	vendSvc, err := vendors.NewService(ctx, db)
	check(err)
	accSvc, err := accounts.NewService(ctx, db)
	check(err)
	cardSvc, err := cards.NewService(ctx, db)
	check(err)
	txSvc, err := transactions.NewService(ctx, db, rawSvc, vendSvc, catSvc, accSvc, cardSvc, parseLLM, parseLLM.Model)
	check(err)
	txSvc.Holder, txSvc.ParseHint = u.Holder, u.ParseHint
	txSvc.OnInsert = cache.Clear
	vendSvc.OnChange = txSvc.Resync
	emiSvc, err := emis.NewService(ctx, db)
	check(err)
	fundSvc, err := funds.NewService(ctx, db)
	check(err)
	stockSvc := stocks.NewService(db, stocks.NewYahoo(yahooURL))
	stockSvc.OnRefresh = cache.Clear
	alertSvc, err := alerts.NewService(ctx, db, stockSvc, fundSvc)
	check(err)
	go alertSvc.Run(jobs, 5*time.Minute)
	portSvc, err := portfolio.NewService(ctx, db, fundSvc, stockSvc, accSvc)
	check(err)
	profSvc := profile.NewService(db)
	mandSvc := mandates.NewService(db)
	jogSvc := brainjogger.NewService(db)
	go jogSvc.Run(jobs, 30*time.Second)
	vehSvc, err := vehicles.NewService(ctx, db, store, jogSvc)
	check(err)
	go vehSvc.Run(jobs, time.Hour)
	budSvc, err := budgets.NewService(ctx, db)
	check(err)
	viewSvc, err := views.NewService(ctx, db)
	check(err)
	dashSvc := dashboard.NewService(db, accSvc, cardSvc, profSvc, emiSvc, fundSvc, stockSvc, mandSvc, chatLLM)
	snapSvc, err := snapshots.NewService(ctx, db, accSvc, cardSvc, emiSvc, fundSvc, stockSvc, profSvc)
	check(err)
	dashSvc.UseSnapshots(snapSvc)
	insSvc := insights.NewService(db)
	copSvc, err := copilot.NewService(ctx, db, accSvc, cardSvc, profSvc, emiSvc, fundSvc, mandSvc, budSvc, catSvc, insSvc, snapSvc, jogSvc)
	check(err)
	dashSvc.UseCopilot(copSvc)
	// Rules run every 15 minutes and whenever a parsed message lands.
	go copSvc.Run(jobs, 15*time.Minute)
	// One row per day (balances, holdings, net worth, spending): fills the past from the transactions, then keeps today's row live.
	go snapSvc.Run(jobs, 15*time.Minute)

	go rawSvc.Sweep(jobs, time.Hour) // raw messages go after 5 days; transactions stay

	// Parse messages as ledger-api inserts them (change stream); sequential, so one LLM call at a time.
	// The watcher also fires on every (re)connect, which catches up anything missed while we were down.
	trigger := make(chan struct{}, 1)
	go rawSvc.WatchInserts(jobs, func() {
		select {
		case trigger <- struct{}{}:
		default: // a pass is already queued; it will pick this one up too
		}
	})
	go func() {
		if n, err := rawSvc.RetryFailed(jobs); err != nil {
			log.Printf("retry failed: %v", err)
		} else if n > 0 {
			log.Printf("requeued %d failed messages", n)
		}
		retry := time.NewTicker(10 * time.Minute) // transient failures (LLM/DB) get another go without a restart
		for {
			select {
			case <-trigger:
			case <-retry.C:
				if n, err := rawSvc.RetryTransient(jobs); err != nil {
					log.Printf("retry transient: %v", err)
				} else if n > 0 {
					log.Printf("requeued %d transiently failed messages", n)
				}
			}
			pctx, pcancel := context.WithTimeout(jobs, 30*time.Minute)
			done := cwlog.Job(pctx, "parse")
			txSvc.ParsePending(pctx)
			done(nil)
			copSvc.Poke()
			pcancel()
		}
	}()
	// The HTTP API is a thin layer over the services, with auth and routing.
	mux := http.NewServeMux()
	categories.RegisterRoutes(mux, categories.NewController(catSvc), auth)
	vendors.RegisterRoutes(mux, vendors.NewController(vendSvc), auth)
	debts.RegisterRoutes(mux, debts.NewController(debts.NewService(db)), auth)
	accounts.RegisterRoutes(mux, accounts.NewController(accSvc), auth)
	cards.RegisterRoutes(mux, cards.NewController(cardSvc), auth)
	transactions.RegisterRoutes(mux, transactions.NewController(txSvc), auth)
	profile.RegisterRoutes(mux, profile.NewController(profSvc), auth)
	emis.RegisterRoutes(mux, emis.NewController(emiSvc), auth)
	mandates.RegisterRoutes(mux, mandates.NewController(mandSvc), auth)
	funds.RegisterRoutes(mux, funds.NewController(fundSvc), auth)
	stocks.RegisterRoutes(mux, stocks.NewController(stockSvc), auth)
	portfolio.RegisterRoutes(mux, portfolio.NewController(portSvc), auth)
	alerts.RegisterRoutes(mux, alerts.NewController(alertSvc), auth)
	dashboard.RegisterRoutes(mux, dashboard.NewController(dashSvc), auth)
	brainjogger.RegisterRoutes(mux, brainjogger.NewController(jogSvc), auth)
	budgets.RegisterRoutes(mux, budgets.NewController(budSvc), auth)
	insights.RegisterRoutes(mux, insights.NewController(insSvc), auth)
	copilot.RegisterRoutes(mux, copilot.NewController(copSvc), auth)
	views.RegisterRoutes(mux, views.NewController(viewSvc), auth)
	snapshots.RegisterRoutes(mux, snapshots.NewController(snapSvc), auth)
	statements.RegisterRoutes(mux, statements.NewController(statements.NewService(db, accSvc, vendSvc, catSvc, u.Holder)), auth)
	vehicles.RegisterRoutes(mux, vehicles.NewController(vehSvc), auth)
	purge.RegisterRoutes(mux, purge.NewController(purge.NewService(db, accSvc)), auth)

	return mux
}
