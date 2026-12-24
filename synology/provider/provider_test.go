package provider

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/docker/compose/v2/pkg/api"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	client "github.com/synology-community/go-synology"
	synologyapi "github.com/synology-community/go-synology/pkg/api"
	"github.com/testcontainers/testcontainers-go"
	testcompose "github.com/testcontainers/testcontainers-go/modules/compose"
)

var providerFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"synology": providerserver.NewProtocol6WithError(New()()),
}

var testAccProtoV6ProviderFactories = providerFactories

func TestMain(m *testing.M) {
	if os.Getenv("TF_ACC") == "" {
		// short circuit non acceptance test runs
		os.Exit(m.Run())
	}

	os.Exit(runAcceptanceTests(m))
}

type logConsumer struct {
	StdOut bool

	ctx context.Context
}

func (l *logConsumer) Accept(logEntry testcontainers.Log) {
	switch logEntry.LogType {
	case testcontainers.StdoutLog:
		tflog.Info(l.ctx, string(logEntry.Content))
	case testcontainers.StderrLog:
		tflog.Error(l.ctx, string(logEntry.Content))
	}
}

// externalDSMEnvVar opts the acceptance tests into an already-running
// DSM named by SYNOLOGY_HOST, SYNOLOGY_USER and SYNOLOGY_PASSWORD instead
// of the docker-compose virtual DSM. It must be set explicitly: CI that
// sets TF_ACC and has SYNOLOGY_* secrets for a real NAS must not reach it
// by accident.
const externalDSMEnvVar = "SYNOLOGY_ACC_EXTERNAL"

// noDSMEnvVar runs the tests without any DSM: the ones that need one skip.
// CI sets it, since Synology allows Virtual DSM only on its own hardware.
const noDSMEnvVar = "SYNOLOGY_ACC_NO_DSM"

func runAcceptanceTests(m *testing.M) int {
	if noDSM, _ := strconv.ParseBool(os.Getenv(noDSMEnvVar)); noDSM {
		return runWithoutVirtualDSM(m)
	}
	if external, _ := strconv.ParseBool(os.Getenv(externalDSMEnvVar)); external {
		return runAgainstExternalDSM(m)
	}

	// Disable Ryuk reaper to avoid connection issues in local development
	if err := os.Setenv("TESTCONTAINERS_RYUK_DISABLED", "true"); err != nil {
		panic(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	logger := NewLogger(ctx)

	_ = testcompose.WithLogger(logger)

	dc, err := testcompose.NewDockerCompose("../../docker-compose.yaml")
	if err != nil {
		// No reachable Docker daemon, e.g. a laptop where Docker is not
		// running: there is no virtual DSM to aim at, as when compose up
		// fails below.
		fmt.Fprintf(os.Stderr, "virtual DSM compose setup failed: %v; running without it\n", err)
		return runWithoutVirtualDSM(m)
	}

	// Don't wait for health check in compose.Up - we'll do our own waiting with waitForDSMAPI
	// The health check may have a long start_period which can cause timeouts in testcontainers
	if err = dc.WithOsEnv().
		Up(ctx, testcompose.Wait(true), testcompose.WithRecreate(api.RecreateDiverged)); err != nil {
		// Community CI sets TF_ACC=1 on every PR. Compose then reports
		// dsm-test unhealthy and a panic here used to fail the whole
		// `go test ./...` job. Tear down whatever compose created, and
		// drop SYNOLOGY_* so TestAccPreCheck skips instead of aiming
		// remaining acceptance tests at a workflow-secret NAS.
		fmt.Fprintf(os.Stderr, "virtual DSM compose up failed: %v; running without it\n", err)
		if downErr := dc.Down(
			context.Background(),
			testcompose.RemoveOrphans(true),
			testcompose.RemoveImagesLocal,
		); downErr != nil {
			fmt.Fprintf(os.Stderr, "virtual DSM compose down failed: %v\n", downErr)
		}
		return runWithoutVirtualDSM(m)
	}

	defer func() {
		logger.Printf("RUNNING TEAR DOWN")
		if err := dc.Down(
			context.Background(),
			testcompose.RemoveOrphans(true),
			testcompose.RemoveImagesLocal,
		); err != nil {
			panic(err)
		}
	}()

	container, err := dc.ServiceContainer(ctx, "dsm")
	if err != nil {
		panic(err)
	}

	lc := &logConsumer{StdOut: os.Getenv("DSM_STDOUT") != "", ctx: ctx}

	testcontainers.WithLogConsumers(lc)

	// Get the host that the container is accessible from
	host, err := container.Host(ctx)
	if err != nil {
		panic(err)
	}

	// Get the mapped port for 5000
	mappedPort, err := container.MappedPort(ctx, "5000/tcp")
	if err != nil {
		panic(err)
	}

	endpoint := fmt.Sprintf("http://%s:%s", host, mappedPort.Port())
	logger.Printf("DSM endpoint: %s", endpoint)

	// Get the mapped port for 5000
	mappedPortHttps, err := container.MappedPort(ctx, "5001/tcp")
	if err != nil {
		panic(err)
	}

	// Convert to HTTPS endpoint
	httpsEndpoint := fmt.Sprintf("https://%s:%s", host, mappedPortHttps.Port())
	logger.Printf("DSM Https Endpoint: %s", httpsEndpoint)

	const user = "terraform"
	const password = "Syn0logy"

	logger.Printf("DSM endpoint: %s", httpsEndpoint)

	if err = os.Setenv("SYNOLOGY_HOST", httpsEndpoint); err != nil {
		panic(err)
	}

	if err = os.Setenv("SYNOLOGY_USER", user); err != nil {
		panic(err)
	}

	if err = os.Setenv("SYNOLOGY_PASSWORD", password); err != nil {
		panic(err)
	}

	if err = os.Setenv("SYNOLOGY_SKIP_CERT_CHECK", "true"); err != nil {
		panic(err)
	}

	// Initialize test client
	cli, err := client.New(synologyapi.Options{
		Host:       httpsEndpoint,
		VerifyCert: false,
		RetryLimit: 5,
	})
	if err != nil {
		panic(err)
	}

	testClient, ok := cli.(*client.Client)
	if !ok {
		panic("failed to cast client")
	}

	// Wait for DSM API to be ready
	if err = waitForDSMAPI(ctx, logger, testClient, user, password); err != nil {
		panic(err)
	}

	return m.Run()
}

// runAgainstExternalDSM runs the tests against the DSM that SYNOLOGY_*
// names, such as a Virtual DSM on a Synology NAS. It checks once that it
// can log in, so a wrong host or password fails the run up front rather
// than in every test.
func runAgainstExternalDSM(m *testing.M) int {
	host := os.Getenv(SYNOLOGY_HOST_ENV_VAR)
	user := os.Getenv(SYNOLOGY_USER_ENV_VAR)
	password := os.Getenv(SYNOLOGY_PASSWORD_ENV_VAR)
	if host == "" || user == "" || password == "" {
		fmt.Fprintf(
			os.Stderr,
			"%s is set, so %s, %s and %s must be set too\n",
			externalDSMEnvVar,
			SYNOLOGY_HOST_ENV_VAR,
			SYNOLOGY_USER_ENV_VAR,
			SYNOLOGY_PASSWORD_ENV_VAR,
		)
		return 1
	}

	testClient, err := newExternalClient()
	if err != nil {
		fmt.Fprintf(os.Stderr, "external DSM %s: %v\n", host, err)
		return 1
	}
	if _, err := testClient.Login(context.Background(), synologyapi.LoginOptions{
		Username:  user,
		Password:  password,
		OTPSecret: os.Getenv(SYNOLOGY_OTP_SECRET_ENV_VAR),
	}); err != nil {
		fmt.Fprintf(os.Stderr, "external DSM %s: cannot log in as %s: %v\n", host, user, err)
		return 1
	}

	fmt.Fprintf(os.Stderr, "running acceptance tests against external DSM %s as %s\n", host, user)
	return m.Run()
}

// newExternalClient returns a client for the DSM that SYNOLOGY_* names. It
// checks the certificate as the provider does, so that no password goes to a
// host that fails the check.
func newExternalClient() (*client.Client, error) {
	tlsConfig, err := tlsSettings{
		skipVerify: os.Getenv(SYNOLOGY_SKIP_CERT_CHECK_ENV_VAR) == "true",
		caFile:     os.Getenv(SYNOLOGY_CA_FILE_ENV_VAR),
		pins:       splitPins(os.Getenv(SYNOLOGY_TLS_SPKI_SHA256_ENV_VAR)),
	}.config()
	if err != nil {
		return nil, err
	}
	api, err := client.New(synologyapi.Options{
		Host: os.Getenv(SYNOLOGY_HOST_ENV_VAR), VerifyCert: true, RetryLimit: 1,
	})
	if err != nil {
		return nil, err
	}
	cli, ok := api.(*client.Client)
	if !ok {
		return nil, fmt.Errorf("unexpected client %T", api)
	}
	transport, ok := cli.Client().HTTPClient.Transport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("unexpected transport %T", cli.Client().HTTPClient.Transport)
	}
	transport.TLSClientConfig = tlsConfig
	return cli, nil
}

// runWithoutVirtualDSM runs the tests with SYNOLOGY_* dropped, so
// TestAccPreCheck skips the acceptance tests instead of aiming them at
// whatever NAS the environment names.
func runWithoutVirtualDSM(m *testing.M) int {
	for _, k := range []string{"SYNOLOGY_HOST", "SYNOLOGY_USER", "SYNOLOGY_PASSWORD"} {
		_ = os.Unsetenv(k)
	}
	return m.Run()
}

func preCheck(t *testing.T) {
	variables := []string{
		"SYNOLOGY_HOST",
		"SYNOLOGY_USER",
		"SYNOLOGY_PASSWORD",
	}

	for _, variable := range variables {
		value := os.Getenv(variable)
		if value == "" {
			t.Skipf("`%s` is not set; skipping acceptance tests", variable)
		}
	}
}

// waitForDSMAPI waits for the DSM API to be ready and accepting requests
// This is necessary because the container may report as healthy before the API is fully initialized.
func waitForDSMAPI(
	ctx context.Context,
	logger *SynoLogger,
	client *client.Client,
	user, password string,
) error {
	maxRetries := 120
	retryDelay := 5 * time.Second

	logger.Printf(
		"Waiting for DSM API to be ready (max %d attempts, %v between attempts)...",
		maxRetries,
		retryDelay,
	)

	for i := range maxRetries {
		_, err := client.Login(ctx, synologyapi.LoginOptions{
			Username: user,
			Password: password,
		})
		if err == nil {
			logger.Printf("✓ DSM API is ready after %d attempts", i+1)
			return nil
		}

		// Check if it's a login error (expected during setup) vs connection error
		if i < maxRetries-1 {
			if (i+1)%10 == 0 {
				logger.Printf(
					"Still waiting... (attempt %d/%d): %v",
					i+1,
					maxRetries,
					err.Error(),
				)
			}
			time.Sleep(retryDelay)
			continue
		}

		return fmt.Errorf(
			"DSM API did not become ready after %d attempts (waited %v): %w",
			maxRetries,
			time.Duration(maxRetries)*retryDelay,
			err,
		)
	}

	return fmt.Errorf("DSM API did not become ready after %d attempts", maxRetries)
}
