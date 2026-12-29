# validemail-go

[![Go Reference](https://pkg.go.dev/badge/github.com/reftechsoftware/validemail-go.svg)](https://pkg.go.dev/github.com/reftechsoftware/validemail-go)

The official Go client for the [ValidEmail](https://validemail.net) email verification API. It checks whether an email address can receive mail, without sending an email to it.

- Check one address, or a list of up to 40,000
- Waits for slow mail servers and rate limits for you
- No dependencies outside Go's standard library

## Install

```bash
go get github.com/reftechsoftware/validemail-go
```

Needs Go 1.23 or newer. Write the path in lower case, as above.

## Check one address

Create an account at [validemail.net](https://validemail.net) and copy your API key. New accounts get 10 free credits.

```go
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
```

Use it on your server only. In an app you give to others, anyone could read your API key.

Every field is explained in the [API reference](https://validemail.net/Docs/response-guide).

## Check a list

```go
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
```

`WaitForList` can take minutes or longer, so run it in a script or a background job, not in a web request. A context with a deadline limits the wait.

Each address checked costs 1 credit. Keep the `bulkID`: you can come back for the results later. `client.DownloadList(ctx, bulkID)` returns the same results as CSV text.

If the connection is lost while a list is being submitted, the client does not send it again, because it may have arrived. Look in your dashboard before you retry.

## Waiting

Some mail servers do not answer at once. `Verify` then waits and asks again, for up to 150 seconds in total. Asking again does not use another credit.

On a sign-up form, you may not want to wait. Set the wait to 0, and accept an `Unknown` address:

```go
client := validemail.New(apiKey, validemail.WithMaxWait(0))
```

A single request can still take about 10 seconds. `validemail.WithTimeout` sets the limit for each request, 60 seconds by default.

## Credits

One check costs 1 credit. Reading your balance is free:

```go
credits, err := client.Balance(ctx)
```

## Errors

A failed call returns a `*validemail.Error` with a `Code`, or the context's own error if the context ended first. The [package page](https://pkg.go.dev/github.com/reftechsoftware/validemail-go#pkg-constants) lists every code.

```go
var e *validemail.Error
if errors.As(err, &e) && e.Code == validemail.CodeNoCredits {
	fmt.Println("Buy credits:", e.BuyURL)
}
```

Error messages never contain your API key.

## Support

info@validemail.net

## License

MIT
