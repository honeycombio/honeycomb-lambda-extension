package extension

import (
	"encoding/base64"
	"os"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/aws/aws-sdk-go/service/kms"
)

const (
	// default buffering options for logs api
	defaultTimeoutMS = 1000
	defaultMaxBytes  = 262144
	defaultMaxItems  = 1000

	// Waiting too long to send a batch of events can be
	// expensive in Lambda. It's reasonable to expect a
	// batch send to complete in this amount of time.
	defaultBatchSendTimeout = time.Second * 15

	// It's very generous to expect an HTTP connection to
	// to be established in this time.
	defaultConnectTimeout = time.Second * 3

	// AWS_LAMBDA_INITIALIZATION_TYPE is "lambda-managed-instances" on LMI, vs.
	// "on-demand"/"provisioned-concurrency"/"snap-start" for Lambda (default).
	initializationTypeManagedInstances = "lambda-managed-instances"
)

type Config struct {
	APIKey     string // Honeycomb API key
	Dataset    string // target dataset at Honeycomb to receive events
	APIHost    string // Honeycomb API URL to which to send events
	Debug      bool   // Enable debug log output from the extension
	RuntimeAPI string // Set by AWS in extension environment. Expected to be hostname:port.
	// IsManagedInstances is true on Lambda Managed Instances, which only allows
	// extensions to register for the SHUTDOWN event (not INVOKE) because a single
	// execution environment handles concurrent invocations.
	IsManagedInstances             bool
	LogsReceiverPort               int
	LogsAPITimeoutMS               int
	LogsAPIMaxBytes                int
	LogsAPIMaxItems                int
	LogsAPIDisablePlatformMessages bool

	// The start-to-finish timeout to send a batch of events to Honeycomb.
	BatchSendTimeout time.Duration

	// The timeout to establish an HTTP connection to Honeycomb API. This value ends
	// up being used as the Dial timeout for the underlying libhoney-go HTTP client. This setting
	// is critical to help reduce impact caused by connectivity issues as it allows us to
	// fail fast and not have to wait for the much longer HTTP client timeout to occur.
	ConnectTimeout time.Duration

	// SampleRate keeps one event in every SampleRate that arrive from the Telemetry
	// API. A value of 1 sends every event.
	SampleRate int
}

// Returns a new Honeycomb extension config with values populated
// from environment variables.
func NewConfigFromEnvironment() Config {
	return Config{
		APIKey:                         getApiKey(),
		Dataset:                        os.Getenv("LIBHONEY_DATASET"),
		APIHost:                        os.Getenv("LIBHONEY_API_HOST"),
		Debug:                          envOrElseBool("HONEYCOMB_DEBUG", false),
		RuntimeAPI:                     os.Getenv("AWS_LAMBDA_RUNTIME_API"),
		IsManagedInstances:             os.Getenv("AWS_LAMBDA_INITIALIZATION_TYPE") == initializationTypeManagedInstances,
		LogsReceiverPort:               3000, // a constant for now
		LogsAPITimeoutMS:               envOrElseInt("LOGS_API_TIMEOUT_MS", defaultTimeoutMS),
		LogsAPIMaxBytes:                envOrElseInt("LOGS_API_MAX_BYTES", defaultMaxBytes),
		LogsAPIMaxItems:                envOrElseInt("LOGS_API_MAX_ITEMS", defaultMaxItems),
		LogsAPIDisablePlatformMessages: envOrElseBool("LOGS_API_DISABLE_PLATFORM_MSGS", false),
		BatchSendTimeout:               envOrElseDuration("HONEYCOMB_BATCH_SEND_TIMEOUT", defaultBatchSendTimeout),
		ConnectTimeout:                 envOrElseDuration("HONEYCOMB_CONNECT_TIMEOUT", defaultConnectTimeout),
		SampleRate:                     envOrElseSampleRate("HONEYCOMB_SAMPLE_RATE"),
	}
}

// envOrElseInt retrieves an environment variable value by the given key,
// return an integer based on that value.
//
// If env var cannot be found by the key or value fails to cast to an int,
// return the given fallback integer.
func envOrElseInt(key string, fallback int) int {
	if value, ok := os.LookupEnv(key); ok {
		v, err := strconv.Atoi(value)
		if err != nil {
			log.Warnf("%s was set to '%s', but failed to parse to an integer. Falling back to default of %d.", key, value, fallback)
			return fallback
		}
		return v
	}
	return fallback
}

// envOrElseBool retrieves an environment variable value by the given key,
// return a boolean based on that value.
//
// If env var cannot be found by the key or value fails to cast to a bool,
// return the given fallback boolean.
func envOrElseBool(key string, fallback bool) bool {
	if value, ok := os.LookupEnv(key); ok {
		v, err := strconv.ParseBool(value)
		if err != nil {
			log.Warnf("%s was set to '%s', but failed to parse to true or false. Falling back to default of %t.", key, value, fallback)
			return fallback
		}
		return v
	}
	return fallback
}

// envOrElseSampleRate retrieves a sample rate from the environment variable
// with the given key. Unset means 1, which sends every event.
//
// A value that is not a whole number, or is below 1, also falls back to 1: it is
// safer to send too much than to silently drop events on a typo.
func envOrElseSampleRate(key string) int {
	rate := envOrElseInt(key, 1)
	if rate < 1 {
		log.Warnf("%s was set to %d, but a sample rate must be 1 or more. Falling back to 1 (send every event).", key, rate)
		return 1
	}
	return rate
}

// envOrElseDuration retrieves an environment variable value by the given key,
// return the result of parsing the value as a duration.
//
// If value is an integer instead of a duration,
// return a duration assuming seconds as the unit.
//
// If env var cannot be found by the key,
// or the value fails to parse as a duration or integer,
// or the result is a duration of 0,
// return the given fallback duration.
func envOrElseDuration(key string, fallback time.Duration) time.Duration {
	value, ok := os.LookupEnv(key)
	if ok {
		dur, err := time.ParseDuration(value)
		if err == nil {
			if dur == 0 {
				log.Warnf("%s was set to '%s', which is an unusable duration for the extension. Falling back to default of %s.", key, value, fallback)
				return fallback
			} else {
				return dur
			}
		}

		v, err := strconv.Atoi(value)
		if err == nil {
			dur_s := time.Duration(v) * time.Second
			log.Warnf("%s was set to %d (an integer, not a duration). Assuming 'seconds' as unit, resulting in %s.", key, v, dur_s)
			return dur_s
		}
		log.Warnf("%s was set to '%s', but failed to parse to a duration. Falling back to default of %s.", key, value, fallback)
	}
	return fallback
}

// kmsDecryptFunc is a function that can be mocked in tests to
// avoid making actual calls to AWS.
var kmsDecryptFunc = func(svc *kms.KMS, input *kms.DecryptInput) (*kms.DecryptOutput, error) {
	return svc.Decrypt(input)
}

// getApiKey checks if KMS_KEY_ID is supplied, and if it is, we assume we are dealing with a KMS-encrypted API key.
// If KMS_KEY_ID is supplied, we must also have a base64 encrypted LIBHONEY_API_KEY.
func getApiKey() string {
	apiKey := os.Getenv("LIBHONEY_API_KEY")
	if apiKey == "" {
		log.Error("LIBHONEY_API_KEY is not set. Please set it to your Honeycomb API key.")
		return ""
	}

	kmsKeyId := os.Getenv("KMS_KEY_ID")
	if kmsKeyId == "" {
		// return unencrypted API Key, no KMS decryption needed
		return apiKey
	}

	// decrypt the API key using KMS
	kmsSession := session.Must(session.NewSession(&aws.Config{
		Region: aws.String(os.Getenv("AWS_REGION")),
	}))

	config := &aws.Config{}
	svc := kms.New(kmsSession, config)
	ciphertext, err := base64.StdEncoding.DecodeString(apiKey)
	if err != nil {
		log.Errorf("unable to decode ciphertext in Honeycomb API key: %v", err)
		return ""
	}

	resp, err := kmsDecryptFunc(svc, &kms.DecryptInput{
		CiphertextBlob: ciphertext,
	})

	if err != nil {
		log.Errorf("Failed to decrypt Honeycomb API key: %v", err)
		return ""
	}
	return string(resp.Plaintext)
}
