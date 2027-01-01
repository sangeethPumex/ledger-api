package main

import (
	"ledger-backend/internal/activity"
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"ledger-backend/internal/db"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/auth"
	"ledger-backend/internal/cwlog"
	"ledger-backend/internal/middleware"
	"ledger-backend/internal/module/accounts"
	"ledger-backend/internal/module/alerts"
	"ledger-backend/internal/module/brainjogger"
	"ledger-backend/internal/module/budgetplan"
	"ledger-backend/internal/module/budgets"
	"ledger-backend/internal/module/cardrsvp"
	"ledger-backend/internal/module/cardimport"
	"ledger-backend/internal/module/cards"
	"ledger-backend/internal/module/categories"
	"ledger-backend/internal/module/copilot"
	"ledger-backend/internal/module/dashboard"
	"ledger-backend/internal/module/debts"
	"ledger-backend/internal/module/emis"
	"ledger-backend/internal/module/funds"
	"ledger-backend/internal/module/insights"
	"ledger-backend/internal/module/mandates"
	"ledger-backend/internal/module/planner"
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
	"ledger-backend/internal/module/weddinglinks"
	"ledger-backend/internal/nim"
)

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
	// One budget for connecting, migrating and building every user's services; a sleeping database needs a few seconds to wake.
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

	// Wedding receipts have their own bucket; without it they can be listed but not uploaded or viewed.
	receipts, err := vehicles.NewStore(ctx, os.Getenv("S3_BUCKET_WEDDING"))
	check(err)
	var plannerFiles planner.Files // stays a true nil without a bucket
	if receipts != nil {
		plannerFiles = receipts
	}

	// The wedding planner still lives in MongoDB; without MONGODB_URI its pages answer 503.
	plannerDB, err := openMongo(os.Getenv("MONGODB_URI"), envOr("MONGODB_DB", "wedding"))
	check(err)
	// A database that is down is waited for (no deadline), not a reason to exit and restart in a loop.
	pool, err := db.OpenWait(context.Background(), mustEnv("DATABASE_URL"), cwlog.Postgres())
	check(err)
	cancel()
	ctx, cancel = context.WithTimeout(context.Background(), 60*time.Second) // the wait above must not eat the setup budget
	defer cancel()
	check(db.Migrate(ctx, pool))

	// Every user gets their own services, caches and background jobs over the shared database; the session picks which set answers.
	// People are rows of ledger.users, signing in with a password (see cmd/setlogin). A change to that table needs a restart.
	sessions := auth.New(pool)
	ing := &raw_transactions.Ingest{Token: os.Getenv("INGEST_TOKEN"), Pool: pool}
	rows, err := pool.Query(ctx, `SELECT id, name, holder, parse_hint, planner_id FROM ledger.users ORDER BY id`)
	check(err)
	users, err := pgx.CollectRows(rows, pgx.RowToStructByPos[user])
	check(err)
	if len(users) == 0 {
		fatalf("ledger.users is empty (see README)")
	}
	team := make([]planner.Person, len(users))
	for i, u := range users {
		team[i] = plannerPerson(u)
	}
	var members []member
	handlers := map[int64]http.Handler{}
	apis := map[int64]http.Handler{} // each user's own API, for a budget planner shared with a partner
	for _, u := range users {
		api := build(ctx, db.For(pool, u.ID), u, chatLLM, parseLLM, store, plannerDB, plannerFiles, team, yahooURL, ing)
		members = append(members, member{u.Name, api})
		apis[u.ID] = api
		own := http.NewServeMux()
		own.Handle("/budget/", budgetplan.Shared(budgetplan.NewService(db.For(pool, u.ID), budgetplan.Sources{}), api, func(id int64) http.Handler { return apis[id] }))
		all := func() []member { return members }
		own.Handle("GET /household", household(all))
		own.Handle("GET /wedding-finance", weddingMoney(plannerDB, team, len(members)-1, all))
		own.Handle("GET /wedding-links/amounts", weddingPaid(all))
		own.Handle("POST /planner/ai/chat", weddingChat(chatLLM, own))
		own.Handle("/", api)
		handlers[u.ID] = cwlog.Tag(u.Name, own)
	}

	// Every endpoint lives under /finance/api, e.g. /finance/api/transactions.
	root := http.NewServeMux()
	root.Handle("/finance/api/", http.StripPrefix("/finance/api", middleware.BySession(sessions.UserID, handlers)))
	// ledger-api forwards each SMS here. Under /finance/api too, so the nginx rule that already serves the app reaches it; the
	// more specific pattern wins over the signed-in API's prefix.
	root.Handle("POST /internal/raw-messages", ing)
	root.Handle("POST /finance/api/internal/raw-messages", ing)
	// The phone's Shortcut can also post each SMS itself, with only its own key.
	root.HandleFunc("POST /finance/api/raw-transactions", ing.ServeDirect)
	root.HandleFunc("POST /finance/api/auth/login", sessions.Login)
	root.HandleFunc("POST /finance/api/auth/logout", sessions.Logout)
	// The public wedding and reception sites post guests' replies here, so no sign-in. Reading them needs one (GET /card-rsvps).
	root.HandleFunc("POST /finance/api/public/card-rsvp", cardrsvp.NewService(pool).Submit)

	log.Printf("listening on :%s for %d user(s)", port, len(users))
	fatalf("%v", http.ListenAndServe(":"+port, cwlog.Requests(root)))
}

// openMongo returns nil without a uri. Connecting is lazy, so a sleeping or unreachable Mongo never stops the finance side.
func openMongo(uri, name string) (*mongo.Database, error) {
	if uri == "" {
		return nil, nil
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return nil, errors.New("MONGODB_URI is not a valid connection string") // the parse error can echo the password
	}
	return client.Database(name), nil
}

// user is a row of ledger.users. Holder is the name on their bank accounts (so own-account moves read as transfers);
// ParseHint is optional extra SMS-parsing rules.
type user struct {
	ID                      int64
	Name, Holder, ParseHint string
	PlannerID               string // the id the planner stores for them
}

func plannerPerson(u user) planner.Person {
	id, _ := bson.ObjectIDFromHex(u.PlannerID) // the column only holds 24 hex digits
	name := u.Name
	if name != "" {
		name = strings.ToUpper(name[:1]) + name[1:]
	}
	return planner.Person{ID: id, Name: name}
}

// build wires every module over one user's rows and returns their API.
func build(ctx context.Context, d *db.DB, u user, chatLLM, parseLLM *nim.Client, store *vehicles.Store, plannerDB *mongo.Database, plannerFiles planner.Files, team []planner.Person, yahooURL string, ing *raw_transactions.Ingest) http.Handler {
	// The slowest pages answer from memory for a short while. Any write through the API or a newly parsed transaction empties it.
	cache := middleware.NewCache(45*time.Second, "/dashboard", "/dashboard/daily", "/dashboard/networth", "/insights", "/insights/patterns")
	auth := cache.Wrap                                   // the session was checked by middleware.BySession, before any cache is read
	jobs := cwlog.WithUser(context.Background(), u.Name) // labels the background jobs' log events
	rawSvc := raw_transactions.NewService(d)
	catSvc, err := categories.NewService(ctx, d)
	check(err)
	vendSvc := vendors.NewService(d)
	if store != nil { // a nil *Store in the interface would not be nil
		vendSvc.Files = store
	}
	accSvc, err := accounts.NewService(ctx, d)
	check(err)
	cardSvc := cards.NewService(d)
	txSvc, err := transactions.NewService(ctx, d, rawSvc, vendSvc, catSvc, accSvc, cardSvc, parseLLM, parseLLM.Model)
	check(err)
	txSvc.Holder, txSvc.ParseHint = u.Holder, u.ParseHint
	vendSvc.OnChange = txSvc.Resync
	emiSvc := emis.NewService(d)
	fundSvc := funds.NewService(d)
	stockSvc := stocks.NewService(d, stocks.NewYahoo(yahooURL))
	stockSvc.OnRefresh = cache.Clear
	alertSvc := alerts.NewService(d, stockSvc, fundSvc)
	go alertSvc.Run(jobs, 5*time.Minute)
	portSvc := portfolio.NewService(d, fundSvc, stockSvc, accSvc)
	profSvc := profile.NewService(d)
	mandSvc := mandates.NewService(d)
	jogSvc := brainjogger.NewService(d)
	go jogSvc.Run(jobs, 30*time.Second)
	vehSvc := vehicles.NewService(d, store, jogSvc)
	go vehSvc.Run(jobs, time.Hour)
	budSvc := budgets.NewService(d)
	viewSvc := views.NewService(d)
	dashSvc := dashboard.NewService(d, accSvc, cardSvc, profSvc, emiSvc, fundSvc, stockSvc, mandSvc, chatLLM)
	snapSvc := snapshots.NewService(d, accSvc, cardSvc, emiSvc, fundSvc, stockSvc, profSvc)
	dashSvc.UseSnapshots(snapSvc)
	// A new or changed transaction reaches the daily rows (balance and net worth charts) in seconds, not at the next 15-minute turn.
	snapSvc.OnRefresh, cache.OnWrite = cache.Clear, snapSvc.Poke
	txSvc.OnInsert = func() { cache.Clear(); snapSvc.Poke() }
	insSvc := insights.NewService(d)
	copSvc := copilot.NewService(d, accSvc, cardSvc, profSvc, emiSvc, fundSvc, mandSvc, budSvc, catSvc, insSvc, snapSvc, jogSvc)
	dashSvc.UseCopilot(copSvc)
	linkSvc := weddinglinks.NewService(d)
	dashSvc.UseWeddingSpend(linkSvc.ByDay)
	copSvc.UseWeddingSpend(linkSvc.ByDay)
	// Rules run every 15 minutes and whenever a parsed message lands.
	go copSvc.Run(jobs, 15*time.Minute)
	// One row per day (balances, holdings, net worth, spending): fills the past from the transactions, then keeps today's row live.
	go snapSvc.Run(jobs, 15*time.Minute)

	go rawSvc.Sweep(jobs, time.Hour) // raw messages go after 5 days; transactions stay

	// Parse messages as ledger-api inserts them; sequential, so one LLM call at a time.
	// The watcher fires once at start, which catches up anything missed while we were down.
	trigger := make(chan struct{}, 1)
	parseSoon := func() {
		select {
		case trigger <- struct{}{}:
		default: // a pass is already queued; it will pick this one up too
		}
	}
	ing.Register(u.ID, raw_transactions.Target{Svc: rawSvc, Parse: parseSoon})
	go rawSvc.WatchInserts(jobs, parseSoon)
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
				if !activity.Allow(false) {
					continue
				}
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
	debts.RegisterRoutes(mux, debts.NewController(debts.NewService(d)), auth)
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
	budgetplan.RegisterRoutes(mux, budgetplan.NewController(budgetplan.NewService(d, budgetplan.Sources{Emis: emiSvc, Mandates: mandSvc, Cards: cardSvc, Funds: fundSvc, Profile: profSvc, Cats: catSvc})), auth)
	insights.RegisterRoutes(mux, insights.NewController(insSvc), auth)
	copilot.RegisterRoutes(mux, copilot.NewController(copSvc), auth)
	views.RegisterRoutes(mux, views.NewController(viewSvc), auth)
	snapshots.RegisterRoutes(mux, snapshots.NewController(snapSvc), auth)
	cardimport.RegisterRoutes(mux, cardimport.NewController(cardimport.NewService(d, cardSvc, vendSvc)), auth)
	statements.RegisterRoutes(mux, statements.NewController(statements.NewService(d, accSvc, vendSvc, catSvc, u.Holder)), auth)
	vehicles.RegisterRoutes(mux, vehicles.NewController(vehSvc), auth)
	purge.RegisterRoutes(mux, purge.NewController(purge.NewService(d)), auth)

	planner.RegisterRoutes(mux, plannerDB, plannerFiles, plannerPerson(u), team, linkSvc.CleanUp) // shared data, so not in this user's cache
	weddinglinks.RegisterRoutes(mux, linkSvc, func() { cache.Clear(); copSvc.Invalidate() }, auth)
	cardrsvp.RegisterRoutes(mux, cardrsvp.NewService(d.Pool), auth) // shared by everyone, like the planner

	return mux
}
