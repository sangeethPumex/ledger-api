// Command setlogin gives a person their password sign-in: it makes (or checks) the Neon Auth account for an email and links
// it to their row of ledger.users. The password is read from standard input.
//
//	go run ./cmd/setlogin -user me -email me@example.com
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/joho/godotenv"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"ledger-backend/internal/auth"
	"ledger-backend/internal/db"
)

func main() {
	name := flag.String("user", "", "ledger.users name")
	email := flag.String("email", "", "the email to sign in with")
	flag.Parse()
	_ = godotenv.Load(".env")
	if *name == "" || !strings.Contains(*email, "@") || os.Getenv("NEON_AUTH_URL") == "" || os.Getenv("DATABASE_URL") == "" || os.Getenv("NEON_AUTH_DATABASE_URL") == "" {
		log.Fatal("need -user, -email, and NEON_AUTH_URL, NEON_AUTH_DATABASE_URL and DATABASE_URL in the environment or .env")
	}
	fmt.Print("Password (8 or more characters; it shows as you type): ")
	password, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if password = strings.TrimRight(password, "\r\n"); len(password) < 8 {
		log.Fatal("password is too short")
	}
	if err := run(context.Background(), strings.ToLower(*name), strings.ToLower(*email), password); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, name, email, password string) error {
	pool, err := db.Open(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	d, err := db.ForName(ctx, pool, name)
	if err != nil {
		return err
	}
	neon, err := db.OpenWait(ctx, os.Getenv("NEON_AUTH_DATABASE_URL"))
	if err != nil {
		return err
	}
	defer neon.Close()
	a := auth.New(pool, neon, os.Getenv("NEON_AUTH_URL"))
	acc, signUpErr := a.SignUp(ctx, email, password, name)
	if signUpErr != nil { // the account may exist already: the password proves it is theirs
		if acc, err = a.CheckPassword(ctx, email, password); err != nil {
			return fmt.Errorf("could not create the account (%v) or sign in to it (%w)", signUpErr, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE ledger.users SET auth_user_id = $2 WHERE id = $1`, d.UserID, acc.User.ID); db.IsDuplicate(err) {
		return errors.New("that email already belongs to another person")
	} else if err != nil {
		return err
	}
	// The same check the server makes on every request, so a mismatch shows here and not at the login page.
	if id, ok, err := a.UserID(ctx, acc.Token); err != nil || !ok || id != d.UserID {
		return fmt.Errorf("linked, but the new session does not resolve to %s (%v)", name, err)
	}
	if err := a.End(ctx, acc.Token); err != nil {
		return err
	}
	fmt.Printf("%s can now sign in as %q or %q\n", name, name, email)
	return keepPlannerID(ctx, d, name)
}

// keepPlannerID reuses the person's old planner-be user id, so what they paid and were assigned stays theirs.
func keepPlannerID(ctx context.Context, d *db.DB, name string) error {
	uri := os.Getenv("MONGODB_URI")
	if uri == "" {
		fmt.Println("MONGODB_URI not set: planner history is not linked")
		return nil
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return errors.New("MONGODB_URI is not a valid connection string")
	}
	defer func() { _ = client.Disconnect(ctx) }()
	dbName := os.Getenv("MONGODB_DB")
	if dbName == "" {
		dbName = "wedding"
	}
	var old struct {
		ID bson.ObjectID `bson:"_id"`
	}
	err = client.Database(dbName).Collection("users").FindOne(ctx, bson.M{"username": name}).Decode(&old)
	if errors.Is(err, mongo.ErrNoDocuments) {
		fmt.Println("no planner-be user of that name: nothing to link")
		return nil
	} else if err != nil {
		return fmt.Errorf("read the old planner user: %w", err)
	}
	if _, err := d.Exec(ctx, `UPDATE ledger.users SET planner_id = $2 WHERE id = $1`, d.UserID, old.ID.Hex()); err != nil {
		return err
	}
	fmt.Println("planner history linked")
	return nil
}
