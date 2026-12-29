package validemail_test

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/reftechsoftware/validemail-go"
)

func ExampleClient_Verify() {
	client := validemail.New(os.Getenv("VALIDEMAIL_API_KEY"))

	result, err := client.Verify(context.Background(), "someone@example.com")
	if err != nil {
		log.Fatal(err) // the check failed, not the address
	}
	switch {
	case result.State == validemail.StateNotDeliverable || result.State == validemail.StateInvalidFormat:
		fmt.Println("The address cannot receive mail. Ask for another one.")
	case result.State == validemail.StateDeliverable && result.IsValid && result.Score >= 80:
		fmt.Println("Safe to send.")
	default:
		// No final answer yet, or a lower score, for example because the
		// domain accepts every address. Do not treat it as a bad address.
		fmt.Println("Not certain.")
	}
}

func ExampleClient_SubmitList() {
	ctx := context.Background()
	client := validemail.New(os.Getenv("VALIDEMAIL_API_KEY"))

	bulkID, err := client.SubmitList(ctx, "October signups", []string{"a@example.com", "b@example.com"})
	if err != nil {
		log.Fatal(err)
	}
	_, err = client.WaitForList(ctx, bulkID, 30*time.Second, func(s validemail.ListStatus) {
		fmt.Printf("%d of %d\n", s.Processed, s.Total)
	})
	if err != nil {
		log.Fatal(err)
	}
	rows, err := client.ListResults(ctx, bulkID)
	if err != nil {
		log.Fatal(err)
	}
	for _, row := range rows {
		fmt.Println(row["Email"], row["State"], row["Score"])
	}
}

func ExampleError() {
	client := validemail.New(os.Getenv("VALIDEMAIL_API_KEY"))

	_, err := client.Balance(context.Background())
	var e *validemail.Error
	if errors.As(err, &e) && e.Code == validemail.CodeNoCredits {
		fmt.Println("Buy credits:", e.BuyURL)
	}
}
