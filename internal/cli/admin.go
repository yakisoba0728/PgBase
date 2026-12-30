package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/yakisoba0728/PgBase/internal/adminauth"
	"github.com/yakisoba0728/PgBase/internal/mailer"
)

const adminUsage = "usage: pgbase admin <create|reset-password|upsert|update|delete|otp|ip> ..."

func (runtime *databaseRuntime) administratorService() *adminauth.Service {
	return adminauth.NewService(runtime.pool, adminauth.NewArgon2idPasswords(), runtime.options.TokenSecret,
		runtime.options.SetupToken, runtime.options.AdminSessionTTL, nil)
}

// Every admin command validates and normalizes the account before prompting
// for credentials or opening a database connection.
func parseAdminEmail(flags *flag.FlagSet, args []string, invalid configurationError) (string, error) {
	email := flags.String("email", "", "")
	if !parseFlagsOnly(flags, args) || *email == "" {
		return "", invalid
	}
	normalized, err := adminauth.NormalizeEmail(*email)
	if err != nil {
		return "", configurationError{err: err, message: "invalid administrator email"}
	}
	return normalized, nil
}

func runAdmin(ctx context.Context, args []string, env environment, streams IO) error {
	if len(args) == 0 {
		return configurationError{err: errors.New("invalid admin usage"), message: adminUsage}
	}
	operation := args[0]
	if operation == "otp" || operation == "ip" {
		return runAdminPolicy(ctx, operation, args[1:], env, streams)
	}
	if operation != "create" && operation != "reset-password" && operation != "upsert" && operation != "update" && operation != "delete" {
		return configurationError{err: errors.New("invalid admin usage"), message: adminUsage}
	}
	usage := "usage: pgbase admin " + operation + " --email EMAIL"
	passwordOperation := operation != "delete"
	if passwordOperation {
		usage += " [--password-stdin]"
	}
	flags := commandFlags("admin " + operation)
	passwordFromStdin := flags.Bool("password-stdin", false, "")
	email, err := parseAdminEmail(flags, args[1:], configurationError{err: errors.New("invalid admin usage"), message: usage})
	if err != nil {
		return err
	}
	password := ""
	if passwordOperation {
		password, err = readAdministratorPassword(ctx, streams, *passwordFromStdin)
		if err != nil {
			return err
		}
	}
	runtime, err := openDatabase(ctx, env, streams)
	if err != nil {
		return err
	}
	defer runtime.Close()

	service := runtime.administratorService()
	var administrator adminauth.Administrator
	var operationMessage, message string
	switch operation {
	case "create":
		operationMessage, message = "create administrator", "administrator created"
		administrator, err = service.CreateAdministrator(ctx, email, password)
	case "reset-password":
		operationMessage, message = "reset administrator password", "administrator password reset"
		administrator, err = service.ResetAdministratorPassword(ctx, email, password)
	case "upsert", "update":
		operationMessage, message = "upsert administrator", "administrator upserted"
		administrator, _, err = service.UpsertAdministrator(ctx, email, password)
	case "delete":
		operationMessage, message = "delete administrator", "administrator deleted"
		err = service.DeleteAdministrator(ctx, email)
		administrator.Email = email
	}
	if errors.Is(err, adminauth.ErrValidation) {
		return configurationError{err: err, message: "invalid administrator credentials"}
	}
	if err != nil {
		return operationError(runtime.logger, operationMessage, err)
	}
	_, err = fmt.Fprintf(streams.stdout(), "%s: %s\n", message, administrator.Email)
	return err
}

func runAdminPolicy(ctx context.Context, operation string, args []string, env environment, streams IO) error {
	if len(args) == 0 {
		return configurationError{err: errors.New("invalid admin policy usage"), message: adminUsage}
	}
	action := args[0]
	flags := commandFlags("admin " + operation + " " + action)
	cidr := flags.String("cidr", "", "")
	secretStdin := flags.Bool("secret-stdin", false, "")
	email, err := parseAdminEmail(flags, args[1:], configurationError{err: errors.New("invalid admin policy usage"), message: adminUsage})
	if err != nil {
		return err
	}
	if operation == "otp" && action != "enable" && action != "disable" && action != "email" || operation == "ip" && action != "allow" && action != "deny" && action != "list" {
		return configurationError{err: errors.New("invalid admin policy action"), message: adminUsage}
	}
	if (operation == "otp" && action == "enable" && !*secretStdin) || (operation == "ip" && action != "list" && *cidr == "") {
		return configurationError{err: errors.New("invalid admin policy arguments"), message: adminUsage}
	}
	runtime, err := openDatabase(ctx, env, streams)
	if err != nil {
		return err
	}
	defer runtime.Close()
	service := runtime.administratorService()
	switch action {
	case "enable":
		secret, readErr := readSecretLine(streams.stdin())
		if readErr != nil {
			return configurationError{err: readErr, message: "invalid administrator OTP secret"}
		}
		err = service.EnableTOTP(ctx, email, secret)
	case "disable":
		err = service.DisableTOTP(ctx, email)
	case "email":
		return runAdminEmailOTP(ctx, runtime, service, email, streams.stdout())
	case "allow":
		err = service.AllowIP(ctx, email, *cidr)
	case "deny":
		err = service.DenyIP(ctx, email, *cidr)
	case "list":
		prefixes, err := service.ListIP(ctx, email)
		if err != nil {
			return adminPolicyError(runtime, err)
		}
		for _, prefix := range prefixes {
			if _, err := fmt.Fprintln(streams.stdout(), prefix); err != nil {
				return err
			}
		}
		return nil
	}
	if err != nil {
		return adminPolicyError(runtime, err)
	}
	_, err = fmt.Fprintf(streams.stdout(), "administrator policy updated: %s\n", email)
	return err
}

func adminPolicyError(runtime *databaseRuntime, err error) error {
	if errors.Is(err, adminauth.ErrValidation) {
		return configurationError{err: err, message: "invalid administrator policy"}
	}
	return operationError(runtime.logger, "update administrator policy", err)
}

func runAdminEmailOTP(ctx context.Context, runtime *databaseRuntime, service *adminauth.Service, email string, stdout io.Writer) error {
	smtp := runtime.options.SMTP
	sender, err := mailer.NewSMTP(mailer.SMTPConfig{
		Address: smtp.Address, From: smtp.From, Username: smtp.Username, Password: smtp.Password,
		ServerName: smtp.ServerName, ImplicitTLS: smtp.ImplicitTLS, AllowInsecure: smtp.AllowInsecure, Timeout: smtp.Timeout,
	})
	if err != nil {
		return configurationError{err: err, message: "administrator email OTP requires SMTP configuration"}
	}
	if err := service.ConfigureEmailOTP(sender, 5*time.Minute); err != nil {
		return adminPolicyError(runtime, err)
	}
	issued, err := service.IssueEmailOTP(ctx, email)
	if err != nil {
		return adminPolicyError(runtime, err)
	}
	_, err = fmt.Fprintf(stdout, "administrator email OTP created: %s\n├─ Id:    %s\n├─ Pass:  %s\n└─ Valid: %ds\n", email, issued.ID, issued.Code, int(time.Until(issued.ExpiresAt).Seconds()))
	return err
}

func readSecretLine(reader io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(reader, 513))
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if value == "" || len(data) > 512 || strings.ContainsAny(value, "\r\n") {
		return "", errors.New("invalid secret")
	}
	return value, nil
}
