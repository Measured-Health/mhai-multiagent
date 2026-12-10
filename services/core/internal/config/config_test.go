package config

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const goodKey = "0123456789abcdef0123456789abcdef" // 32 bytes, synthetic

func setEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for _, k := range []string{"CORE_ENV", "HTTP_ADDR", "DATABASE_URL", "NATS_URL", "NATS_NKEY_SEED_PATH", "NATS_GATEWAY_PASSWORD", "NATS_WORKER_PASSWORD",
		"ACCESS_KEY_PATH", "REQUEST_KEY_PATH", "MFA_ENCRYPTION_KEY", "BFF_SERVICE_KEYS", "BREACHED_LIST_PATH", "CORE_API_DOCS",
		"NATS_TLS_CA_PATH", "NATS_TLS_CERT_PATH", "NATS_TLS_KEY_PATH", "NATS_JS_REPLICAS", "JOBS_PIPELINE_MAX_ACK_PENDING",
		"INTELLIGENCE_QUERY_CAP", "CORE_HTTP_API", "CORE_NATS_API_CONCURRENCY", "CORE_ALLOW_SINGLE_NODE",
		"CORE_CLOUD_PROVIDERS", "CORE_OWN_MODEL_ALLOWED", "CORE_EMR_ENABLED", "CORE_EMR_SEAL_PUBLIC_KEY_PATH", "CORE_EMR_CONNECTOR_TYPES",
		"CORE_IDEMPOTENCY_HMAC_KEY_PATH", "CORE_EMR_ALLOW_NULL_MRN", "CORE_EMR_RETENTION_SWEEP",
		"CORE_PATIENT_LOOKUP_PER_MINUTE", "CORE_PATIENT_LOOKUP_PER_DAY", "CORE_PATIENT_LOOKUP_HOSPITAL_PER_DAY",
		"ANALYSIS_REF_HMAC_KEY_FILE", "ANALYSIS_REF_ENC_KEY_FILE", "ANALYSIS_DRILL_KEY_FILE", "ANALYSIS_NOTE_KEY_FILE", "ANALYSIS_NAMED_IDENTITY",
		"CORE_AUDIT_EXPORTS", "CORE_DRAFTS", "ANALYSIS_INGEST", "CORE_CLOUD_RESERVATION_REAPER", "CORE_CLOUD_RESERVATION_REAP_AFTER",
		"CORE_DOCUMENTS_ENABLED", "CORE_DELIVERY", "CORE_APP_URL", "CORE_NOTIFY_ENABLED",
		"CORE_RETENTION_SWEEP", "CORE_RETENTION_SIGNOFF", "CORE_RETENTION_CONFIRMED", "CORE_QUESTION_TEXT_TTL"} {
		t.Setenv(k, "")
	}
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func TestLoadFailsOnMissingSecret(t *testing.T) {
	setEnv(t, map[string]string{"BFF_SERVICE_KEYS": goodKey})
	_, err := Load()
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "MFA_ENCRYPTION_KEY") {
		t.Fatalf("error should name the variable, got %q", err)
	}
}

func TestLoadRejectsPlaceholder(t *testing.T) {
	for _, bad := range []string{"change-me", "changeme", "placeholder", "short-key-under-32-bytes",
		"change-me-change-me-change-me-xx", "Prefix-ChangeMe-0123456789abcdefghij", "0123456789abcdef-PLACEHOLDER-0123456789"} {
		setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": bad, "BFF_SERVICE_KEYS": goodKey})
		_, err := Load()
		if err == nil {
			t.Fatalf("%q should be rejected", bad)
		}
		if !strings.Contains(err.Error(), "MFA_ENCRYPTION_KEY") {
			t.Fatalf("error should name the variable, got %q", err)
		}
		if !strings.Contains(strings.ToLower(bad), "placeholder") && strings.Contains(err.Error(), bad) {
			t.Fatalf("error must not echo the value, got %q", err)
		}
	}
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": "changeme"})
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "BFF_SERVICE_KEYS") {
		t.Fatalf("placeholder BFF key should be rejected, got %v", err)
	}
}

func TestLoadOK(t *testing.T) {
	setEnv(t, map[string]string{
		"MFA_ENCRYPTION_KEY": goodKey,
		"BFF_SERVICE_KEYS":   goodKey + "," + strings.ToUpper(goodKey),
		"HTTP_ADDR":          ":9999",
	})
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != ":9999" || string(c.MFAKey) != goodKey || len(c.BFFServiceKeys) != 2 {
		t.Fatalf("unexpected config: %+v", c)
	}
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey})
	c, _ = Load()
	if c.HTTPAddr != ":8080" || c.Env != "production" {
		t.Fatalf("defaults wrong: %+v", c)
	}
}

func TestLoadRejectsPlaceholderNATSCredentials(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	cases := []struct{ name, key, val string }{
		{"url password", "NATS_URL", "nats://gateway:changemeLettersAndDigitsOnly@nats:4222"},
		{"url hyphen", "NATS_URL", "nats://gateway:change-me@nats:4222"},
		{"database password", "DATABASE_URL", "postgres://core_app:changemeLettersAndDigitsOnly@postgres:5432/mhai"},
	}
	for _, c := range cases {
		env := map[string]string{}
		for k, v := range base {
			env[k] = v
		}
		env[c.key] = c.val
		setEnv(t, env)
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), c.key) {
			t.Fatalf("%s: want an error naming %s, got %v", c.name, c.key, err)
		}
		if strings.Contains(err.Error(), "LettersAndDigits") || strings.Contains(err.Error(), "change-me") {
			t.Fatalf("%s: error echoes the value: %q", c.name, err)
		}
	}
}

func TestLoadRejectsMalformedNATSURLWithoutEchoing(t *testing.T) {
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey,
		"NATS_URL": "nats://gateway:s3cretpw@host:abc"})
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), "NATS_URL") {
		t.Fatalf("want NATS_URL error, got %v", err)
	}
	if strings.Contains(err.Error(), "s3cretpw") {
		t.Fatalf("error leaks the password: %q", err)
	}
}

func TestLoadAcceptsRealNATSCredentialsAndSeedPath(t *testing.T) {
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey,
		"NATS_URL": "nats://gateway:k7Qw93hZ@nats:4222", "NATS_NKEY_SEED_PATH": "/run/secrets/seed"})
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.NATSNkeySeedPath != "/run/secrets/seed" {
		t.Fatalf("seed path = %q", c.NATSNkeySeedPath)
	}
}

// The core service reads only its own NATS credentials (in NATS_URL or the
// NKey seed): the worker's and the standalone server passwords are not its
// business, so it neither needs nor checks them.
func TestLoadIgnoresOtherServicesSecrets(t *testing.T) {
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey,
		"NATS_WORKER_PASSWORD": "PLACEHOLDER", "NATS_GATEWAY_PASSWORD": "changeme"})
	if _, err := Load(); err != nil {
		t.Fatalf("core config read another service's secret: %v", err)
	}
}

// serve needs the database, NATS and the signing key; the errors name the
// variables only.
func TestValidateServe(t *testing.T) {
	if err := (Config{}).ValidateServe(); err == nil ||
		!strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "NATS_URL") ||
		!strings.Contains(err.Error(), "ACCESS_KEY_PATH") {
		t.Fatalf("want all three named, got %v", err)
	}
	ok := Config{Env: "development", DatabaseURL: "postgres://u:p@h/db", NATSURL: "nats://h:4222", AccessKeyPath: "/k.pem", RequestKeyPath: "/r.pem"}
	if err := ok.ValidateServe(); err != nil {
		t.Fatal(err)
	}
}

// serve needs the request-token key too (spec §7.2), in its own file: one
// key must never sign both token kinds.
func TestServeNeedsRequestKey(t *testing.T) {
	c := Config{Env: "development", DatabaseURL: "postgres://u:p@h/db", NATSURL: "nats://h:4222", AccessKeyPath: "/keys/access.pem"}
	if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "REQUEST_KEY_PATH") {
		t.Fatalf("want REQUEST_KEY_PATH named, got %v", err)
	}
	c.RequestKeyPath = c.AccessKeyPath
	err := c.ValidateServe()
	if err == nil || !strings.Contains(err.Error(), "REQUEST_KEY_PATH") || strings.Contains(err.Error(), "/keys/") {
		t.Fatalf("same file for both keys: %v", err)
	}
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey, "REQUEST_KEY_PATH": "/keys/request.pem"})
	got, err := Load()
	if err != nil || got.RequestKeyPath != "/keys/request.pem" {
		t.Fatalf("Load: %q %v", got.RequestKeyPath, err)
	}
}

// Login passwords for the compose init step: placeholders and short values
// are refused, and the error names the variable, not the value.
func TestCheckPassword(t *testing.T) {
	for _, bad := range []string{"", "short", "changemeReplaceWithLettersAndDigits", "PLACEHOLDERxxxxxxxxxxxx"} {
		err := CheckPassword("CORE_DB_PASSWORD", bad)
		if err == nil || !strings.Contains(err.Error(), "CORE_DB_PASSWORD") {
			t.Fatalf("%q: %v", bad, err)
		}
		if bad != "" && strings.Contains(err.Error(), bad) {
			t.Fatalf("error echoes the value: %v", err)
		}
	}
	if err := CheckPassword("CORE_DB_PASSWORD", "test-only-core-db-password"); err != nil {
		t.Fatal(err)
	}
}

func TestAPIDocsSwitch(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for _, c := range []struct {
		env, flag string
		want      bool
		bad       bool
	}{
		{"", "", false, false}, // unset env is production: docs off
		{"development", "", true, false},
		{"production", "", false, false},
		{"preview", "", false, false},
		{"Production", "", false, false},
		{"production", "true", true, false},
		{"development", "false", false, false},
		{"preview", "1", true, false},
		{"development", "yes please", false, true},
	} {
		kv := map[string]string{"CORE_ENV": c.env, "CORE_API_DOCS": c.flag}
		for k, v := range base {
			kv[k] = v
		}
		setEnv(t, kv)
		got, err := Load()
		if c.bad {
			if err == nil || !strings.Contains(err.Error(), "CORE_API_DOCS") || strings.Contains(err.Error(), c.flag) {
				t.Errorf("flag %q: error %v", c.flag, err)
			}
			continue
		}
		if err != nil || got.APIDocs != c.want {
			t.Errorf("env %q flag %q: docs %v err %v, want %v", c.env, c.flag, got.APIDocs, err, c.want)
		}
	}
}

// The NATS TLS files, the stream replica count and the pipeline consumer's
// ack window come from the environment; bad values are refused by name.
func TestLoadNATSTLSAndStreams(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.NATSJSReplicas != 1 || c.JobsPipelineMaxAckPending != 8 || c.NATSTLS != (NATSTLS{}) {
		t.Fatalf("defaults: %d %d %+v", c.NATSJSReplicas, c.JobsPipelineMaxAckPending, c.NATSTLS)
	}
	env := map[string]string{"NATS_TLS_CA_PATH": "/tls/ca.pem", "NATS_TLS_CERT_PATH": "/tls/core.pem",
		"NATS_TLS_KEY_PATH": "/tls/core-key.pem", "NATS_JS_REPLICAS": "3", "JOBS_PIPELINE_MAX_ACK_PENDING": "16"}
	for k, v := range base {
		env[k] = v
	}
	setEnv(t, env)
	if c, err = Load(); err != nil {
		t.Fatal(err)
	}
	if c.NATSTLS != (NATSTLS{CAPath: "/tls/ca.pem", CertPath: "/tls/core.pem", KeyPath: "/tls/core-key.pem"}) ||
		c.NATSJSReplicas != 3 || c.JobsPipelineMaxAckPending != 16 {
		t.Fatalf("got %+v %d %d", c.NATSTLS, c.NATSJSReplicas, c.JobsPipelineMaxAckPending)
	}
	for name, bad := range map[string][]string{"NATS_JS_REPLICAS": {"0", "2", "4", "-1", "x", "7"},
		"JOBS_PIPELINE_MAX_ACK_PENDING": {"0", "-3", "abc", "100001"}} {
		for _, v := range bad {
			e := map[string]string{name: v}
			for k, v := range base {
				e[k] = v
			}
			setEnv(t, e)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("%s=%q: %v", name, v, err)
			}
		}
	}
}

// TLS (with a client certificate: verify is on in production) is required
// on the NATS connection everywhere but development; an unknown or empty
// environment fails closed. A partial TLS setting is refused everywhere.
func TestValidateServeRequiresNATSTLSOutsideDevelopment(t *testing.T) {
	full := NATSTLS{CAPath: "/tls/ca.pem", CertPath: "/tls/core.pem", KeyPath: "/tls/core-key.pem"}
	base := Config{DatabaseURL: "postgres://u:p@h/db?sslmode=verify-full", NATSURL: "nats://h:4222", AccessKeyPath: "/k.pem", RequestKeyPath: "/r.pem",
		NATSJSReplicas: 3, SecurityContactName: "Synthetic Security Desk", SecurityContactEmail: "security@pilot-hospital.example"}
	for _, env := range []string{"production", "Production", "staging", ""} {
		c := base
		c.Env = env
		if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "NATS_TLS") {
			t.Fatalf("%q without TLS: %v", env, err)
		}
		c.NATSTLS = full
		if err := c.ValidateServe(); err != nil {
			t.Fatalf("%q with TLS: %v", env, err)
		}
	}
	c := base
	c.Env = "development"
	if err := c.ValidateServe(); err != nil {
		t.Fatalf("development without TLS: %v", err)
	}
	for _, partial := range []NATSTLS{{CAPath: "/tls/ca.pem"}, {CertPath: "/c", KeyPath: "/k"}, {CAPath: "/a", CertPath: "/c"}} {
		c.NATSTLS = partial
		if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "NATS_TLS") || strings.Contains(err.Error(), "/tls/") {
			t.Fatalf("partial %+v: %v", partial, err)
		}
	}
}

// INTELLIGENCE_QUERY_CAP is the questions in flight per hospital (decision
// 8): 10 by default, 1 to 1000.
func TestLoadQueryCap(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	c, err := Load()
	if err != nil || c.IntelligenceQueryCap != 10 {
		t.Fatalf("default: %d %v", c.IntelligenceQueryCap, err)
	}
	e := map[string]string{"INTELLIGENCE_QUERY_CAP": "25"}
	for k, v := range base {
		e[k] = v
	}
	setEnv(t, e)
	if c, err = Load(); err != nil || c.IntelligenceQueryCap != 25 {
		t.Fatalf("25: %d %v", c.IntelligenceQueryCap, err)
	}
	for _, bad := range []string{"0", "-1", "1001", "ten"} {
		e["INTELLIGENCE_QUERY_CAP"] = bad
		setEnv(t, e)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "INTELLIGENCE_QUERY_CAP") {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

// The patient lookup's limits: 5 a minute and 50 a day per clinician,
// 1000 a day per hospital, by default; each bounded, and named on error.
func TestLoadPatientLookupLimits(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	c, err := Load()
	if err != nil || c.PatientLookupPerMinute != 5 || c.PatientLookupPerDay != 50 || c.PatientLookupHospitalPerDay != 1000 {
		t.Fatalf("defaults: %d %d %d %v", c.PatientLookupPerMinute, c.PatientLookupPerDay, c.PatientLookupHospitalPerDay, err)
	}
	for name, cs := range map[string]struct {
		good string
		bad  []string
		got  func(Config) int
	}{
		"CORE_PATIENT_LOOKUP_PER_MINUTE":       {"12", []string{"0", "101", "-1", "five"}, func(c Config) int { return c.PatientLookupPerMinute }},
		"CORE_PATIENT_LOOKUP_PER_DAY":          {"120", []string{"0", "1001", "lots"}, func(c Config) int { return c.PatientLookupPerDay }},
		"CORE_PATIENT_LOOKUP_HOSPITAL_PER_DAY": {"2500", []string{"0", "100001", "1e3"}, func(c Config) int { return c.PatientLookupHospitalPerDay }},
	} {
		e := map[string]string{name: cs.good}
		for k, v := range base {
			e[k] = v
		}
		setEnv(t, e)
		if c, err := Load(); err != nil || strconv.Itoa(cs.got(c)) != cs.good {
			t.Fatalf("%s=%s: %d %v", name, cs.good, cs.got(c), err)
		}
		for _, bad := range cs.bad {
			e[name] = bad
			setEnv(t, e)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("%s=%q: %v", name, bad, err)
			}
		}
	}
}

// CORE_HTTP_API (spec §17.1): on by default until mhai-web's BFF switches to
// NATS. Off, the HTTP listener serves only the probes, on loopback: the
// default address is 127.0.0.1:8080, any other host is refused, and the
// BFF key is no longer needed.
func TestHTTPAPISwitch(t *testing.T) {
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey})
	c, err := Load()
	if err != nil || !c.HTTPAPI || c.HTTPAddr != ":8080" {
		t.Fatalf("default: %+v %v", c, err)
	}
	for _, on := range []string{"on", "true", "ON"} {
		setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey, "CORE_HTTP_API": on})
		if c, err := Load(); err != nil || !c.HTTPAPI {
			t.Fatalf("%q: %+v %v", on, c, err)
		}
	}
	// On, the BFF key is still required.
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "CORE_HTTP_API": "on"})
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "BFF_SERVICE_KEYS") {
		t.Fatalf("on without a BFF key: %v", err)
	}
	for _, off := range []string{"off", "false", "Off"} {
		setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "CORE_HTTP_API": off})
		c, err := Load()
		if err != nil || c.HTTPAPI || c.HTTPAddr != "127.0.0.1:8080" || len(c.BFFServiceKeys) != 0 {
			t.Fatalf("%q: %+v %v", off, c, err)
		}
	}
	for _, addr := range []string{"127.0.0.1:9090", "[::1]:8080", "127.0.0.2:8080"} {
		setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "CORE_HTTP_API": "off", "HTTP_ADDR": addr})
		if c, err := Load(); err != nil || c.HTTPAddr != addr {
			t.Fatalf("%q: %+v %v", addr, c, err)
		}
	}
	for _, addr := range []string{":8080", "0.0.0.0:8080", "10.0.0.5:8080", "[::]:8080", "core:8080", "localhost:8080", "nonsense"} {
		setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "CORE_HTTP_API": "off", "HTTP_ADDR": addr})
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "HTTP_ADDR") {
			t.Fatalf("off with %q: %v", addr, err)
		}
	}
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey, "CORE_HTTP_API": "maybe"})
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_HTTP_API") {
		t.Fatalf("bad value: %v", err)
	}
}

// CORE_NATS_API_CONCURRENCY bounds the api.v1 messages handled at once.
func TestLoadNATSAPIConcurrency(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	c, err := Load()
	if err != nil || c.NATSAPIConcurrency != 256 {
		t.Fatalf("default: %d %v", c.NATSAPIConcurrency, err)
	}
	e := map[string]string{"CORE_NATS_API_CONCURRENCY": "32"}
	for k, v := range base {
		e[k] = v
	}
	setEnv(t, e)
	if c, err = Load(); err != nil || c.NATSAPIConcurrency != 32 {
		t.Fatalf("32: %d %v", c.NATSAPIConcurrency, err)
	}
	for _, bad := range []string{"0", "-1", "100001", "many"} {
		e["CORE_NATS_API_CONCURRENCY"] = bad
		setEnv(t, e)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_NATS_API_CONCURRENCY") {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

// TestUnsetEnvIsProduction (Task 7 review): an unset CORE_ENV fails
// closed: production, no API docs, NATS TLS required, and no development
// relaxation (test-only intelligence operations are granted only when
// Development is true).
func TestUnsetEnvIsProduction(t *testing.T) {
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey})
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Env != "production" || c.Development() || c.APIDocs {
		t.Fatalf("unset CORE_ENV: env %q development %v docs %v", c.Env, c.Development(), c.APIDocs)
	}
	c.DatabaseURL, c.NATSURL, c.AccessKeyPath, c.RequestKeyPath = "postgres://u:p@h/db", "nats://h:4222", "/k.pem", "/r.pem"
	if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "NATS_TLS") {
		t.Fatalf("unset CORE_ENV without NATS TLS: %v", err)
	}
	for env, want := range map[string]bool{"development": true, " Development ": true, "production": false, "dev": false, "": false} {
		if got := (Config{Env: env}).Development(); got != want {
			t.Errorf("Development(%q) = %v", env, got)
		}
	}
}

// productionServe is a production config ValidateServe accepts.
func productionServe() Config {
	return Config{Env: "production", DatabaseURL: "postgres://u:p@db.internal/mhai?sslmode=verify-full", NATSURL: "tls://h:4222",
		AccessKeyPath: "/k.pem", RequestKeyPath: "/r.pem", NATSJSReplicas: 3,
		NATSTLS:             NATSTLS{CAPath: "/tls/ca.pem", CertPath: "/tls/core.pem", KeyPath: "/tls/core-key.pem"},
		SecurityContactName: "Synthetic Security Desk", SecurityContactEmail: "security@pilot-hospital.example"}
}

// Plan 4 Task 10: the audit integrity page's security contact is required
// outside development, and must be well formed wherever it is set.
func TestValidateServeSecurityContact(t *testing.T) {
	for _, env := range []string{"production", "staging", ""} {
		c := productionServe()
		c.Env, c.SecurityContactName, c.SecurityContactEmail = env, "", ""
		if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "SECURITY_CONTACT_NAME") {
			t.Errorf("%q without a contact: %v", env, err)
		}
	}
	d := Config{Env: "development", DatabaseURL: "postgres://u:p@h/db?sslmode=disable", NATSURL: "nats://h:4222",
		AccessKeyPath: "/k.pem", RequestKeyPath: "/r.pem", NATSJSReplicas: 1}
	if err := d.ValidateServe(); err != nil {
		t.Fatalf("development without a contact: %v", err)
	}
	for _, bad := range [][2]string{
		{"Desk", ""}, {"", "a@b.example"}, {" Desk", "a@b.example"}, {"Desk\u202e", "a@b.example"}, {"Dr P-ABCD12", "a@b.example"},
		{"Desk", "not an address"}, {"Desk", "Desk <a@b.example>"}, {strings.Repeat("n", 121), "a@b.example"},
	} {
		for _, c := range []Config{productionServe(), d} {
			c.SecurityContactName, c.SecurityContactEmail = bad[0], bad[1]
			if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "SECURITY_CONTACT") {
				t.Errorf("%s %q/%q: %v", c.Env, bad[0], bad[1], err)
			}
		}
	}
}

// Final review I-2: outside development core's Postgres connection must be
// sslmode=verify-full (no escape hatch), whatever else the URL says; an
// unknown or empty environment fails closed. Errors never carry the URL.
func TestValidateServeRequiresVerifyFullOutsideDevelopment(t *testing.T) {
	if err := productionServe().ValidateServe(); err != nil {
		t.Fatalf("production with verify-full: %v", err)
	}
	for _, env := range []string{"production", "staging", ""} {
		for _, u := range []string{
			"postgres://u:secret-pw@db.internal/mhai",
			"postgres://u:secret-pw@db.internal/mhai?sslmode=disable",
			"postgres://u:secret-pw@db.internal/mhai?sslmode=require",
			"postgres://u:secret-pw@db.internal/mhai?sslmode=verify-ca",
			"postgres://u:secret-pw@db.internal/mhai?sslmode=prefer",
			"postgres://u:secret-pw@db.internal/mhai?sslmode=verify-full&sslmode=disable",
			"host=db.internal user=u password=secret-pw sslmode=verify-full",
		} {
			c := productionServe()
			c.Env, c.DatabaseURL = env, u
			err := c.ValidateServe()
			if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "sslmode=verify-full") {
				t.Fatalf("%q %q: %v", env, u, err)
			}
			if strings.Contains(err.Error(), "secret-pw") || strings.Contains(err.Error(), "db.internal") {
				t.Fatalf("error carries the URL: %v", err)
			}
		}
	}
	// The single-node escape hatch is for replicas only, never TLS.
	c := productionServe()
	c.DatabaseURL, c.AllowSingleNode = "postgres://u:p@h/db?sslmode=disable", true
	if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "sslmode=verify-full") {
		t.Fatalf("single node without TLS: %v", err)
	}
	// Development (the demo and every test stack) is unchanged.
	d := Config{Env: "development", DatabaseURL: "postgres://u:p@h/db?sslmode=disable", NATSURL: "nats://h:4222",
		AccessKeyPath: "/k.pem", RequestKeyPath: "/r.pem", NATSJSReplicas: 1}
	if err := d.ValidateServe(); err != nil {
		t.Fatalf("development: %v", err)
	}
}

// Final review I-2: outside development JetStream needs 3 or more replicas,
// unless CORE_ALLOW_SINGLE_NODE=true says this is a single-node install on
// purpose (serve then logs a warning: SingleNode).
func TestValidateServeRequiresReplicasOutsideDevelopment(t *testing.T) {
	for _, n := range []int{0, 1} {
		c := productionServe()
		c.NATSJSReplicas = n
		if err := c.ValidateServe(); err == nil || !strings.Contains(err.Error(), "NATS_JS_REPLICAS") ||
			!strings.Contains(err.Error(), "CORE_ALLOW_SINGLE_NODE") {
			t.Fatalf("%d replicas: %v", n, err)
		}
		c.AllowSingleNode = true
		if err := c.ValidateServe(); err != nil {
			t.Fatalf("%d replicas, single node allowed: %v", n, err)
		}
		if !c.SingleNode() {
			t.Fatalf("%d replicas allowed: no warning", n)
		}
	}
	for _, n := range []int{3, 5} {
		c := productionServe()
		c.NATSJSReplicas = n
		if err := c.ValidateServe(); err != nil || c.SingleNode() {
			t.Fatalf("%d replicas: %v %v", n, err, c.SingleNode())
		}
	}
	d := Config{Env: "development", DatabaseURL: "postgres://u:p@h/db", NATSURL: "nats://h:4222",
		AccessKeyPath: "/k.pem", RequestKeyPath: "/r.pem", NATSJSReplicas: 1}
	if err := d.ValidateServe(); err != nil || d.SingleNode() {
		t.Fatalf("development, 1 replica: %v %v", err, d.SingleNode())
	}
}

// CORE_ALLOW_SINGLE_NODE is true or false; anything else is refused.
func TestLoadAllowSingleNode(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for v, want := range map[string]bool{"": false, "true": true, "TRUE": true, "false": false} {
		e := map[string]string{"CORE_ALLOW_SINGLE_NODE": v}
		for k, x := range base {
			e[k] = x
		}
		setEnv(t, e)
		c, err := Load()
		if err != nil || c.AllowSingleNode != want {
			t.Fatalf("%q: %v %v", v, c.AllowSingleNode, err)
		}
	}
	e := map[string]string{"CORE_ALLOW_SINGLE_NODE": "yes-please"}
	for k, x := range base {
		e[k] = x
	}
	setEnv(t, e)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_ALLOW_SINGLE_NODE") {
		t.Fatalf("bad value: %v", err)
	}
}

// CORE_CLOUD_PROVIDERS (cloud model providers plan, Task 2): empty by
// default (a fresh deployment enables no provider); a comma list of
// openai, anthropic, xai and gemini, each at most once; anything else refuses the
// start, naming the variable and never its value.
func TestConfigCloudProviders(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	c, err := Load()
	if err != nil || len(c.CloudProviders) != 0 {
		t.Fatalf("default: %v %v", c.CloudProviders, err)
	}
	with := func(v string) map[string]string {
		e := map[string]string{"CORE_CLOUD_PROVIDERS": v}
		for k, x := range base {
			e[k] = x
		}
		return e
	}
	for v, want := range map[string]string{
		"anthropic":                   "anthropic",
		"openai,anthropic":            "anthropic,openai",
		" xai , openai ":              "openai,xai",
		"openai,anthropic,xai":        "anthropic,openai,xai",
		"gemini":                      "gemini",
		"xai,gemini,openai,anthropic": "anthropic,gemini,openai,xai",
		"   ":                         "",
	} {
		setEnv(t, with(v))
		c, err := Load()
		if err != nil || strings.Join(c.CloudProviders, ",") != want {
			t.Errorf("%q: %v %v, want %s", v, c.CloudProviders, err, want)
		}
	}
	for _, bad := range []string{"gemini-SYNTH", "Gemini", "gemini,gemini", "google", "openai,openai", "OpenAI", "openai,", ",xai", "openai;xai", "local", "none"} {
		setEnv(t, with(bad))
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "CORE_CLOUD_PROVIDERS") || strings.Contains(err.Error(), bad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := ParseCloudProviders("openai,openai"); err == nil {
		t.Error("ParseCloudProviders took a duplicate")
	}
}

// K4: EMR is off unless CORE_EMR_ENABLED says true; on, serve needs the
// emr service's sealing public key (EMR design §6.2).
func TestConfigEMREnabled(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	c, err := Load()
	if err != nil || c.EMREnabled || c.EMRSealPublicKeyPath != "" {
		t.Fatalf("default: %+v %v", c, err)
	}
	for raw, want := range map[string]bool{"true": true, "TRUE": true, " false ": false, "": false} {
		m := map[string]string{"CORE_EMR_ENABLED": raw}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if c, err := Load(); err != nil || c.EMREnabled != want {
			t.Errorf("%q: %v %v", raw, c.EMREnabled, err)
		}
	}
	for _, bad := range []string{"yes", "1", "on", "maybe"} {
		m := map[string]string{"CORE_EMR_ENABLED": bad}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_EMR_ENABLED") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	ok := Config{Env: "development", DatabaseURL: "postgres://u:p@h/db", NATSURL: "nats://h:4222", AccessKeyPath: "/k.pem",
		RequestKeyPath: "/r.pem", EMREnabled: true}
	if err := ok.ValidateServe(); err == nil || !strings.Contains(err.Error(), "CORE_EMR_SEAL_PUBLIC_KEY_PATH") ||
		!strings.Contains(err.Error(), "CORE_IDEMPOTENCY_HMAC_KEY_PATH") {
		t.Fatalf("enabled without the seal key or the idempotency key: %v", err)
	}
	ok.EMRSealPublicKeyPath = "/emr-seal/seal.pub"
	ok.IdempotencyHMACKeyPath = "/keys/idempotency.key"
	if err := ok.ValidateServe(); err != nil {
		t.Fatal(err)
	}
	ok.EMREnabled = false
	ok.EMRSealPublicKeyPath = ""
	ok.IdempotencyHMACKeyPath = ""
	if err := ok.ValidateServe(); err != nil {
		t.Fatalf("off needs nothing: %v", err)
	}
}

// K4: no connector type is offered unless named; only built types may be
// named, and the development stub only in development.
func TestConfigEMRConnectorTypes(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	if c, err := Load(); err != nil || len(c.EMRConnectorTypes) != 0 {
		t.Fatalf("default: %v %v", c.EMRConnectorTypes, err)
	}
	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	setEnv(t, with("CORE_ENV", "development", "CORE_EMR_CONNECTOR_TYPES", " stub "))
	if c, err := Load(); err != nil || len(c.EMRConnectorTypes) != 1 || c.EMRConnectorTypes[0] != "stub" {
		t.Fatalf("development stub: %v %v", c.EMRConnectorTypes, err)
	}
	for env, raw := range map[string]string{
		"production":  "stub",             // the stub is development-only
		"development": "document_archive", // not built yet
		"staging":     "hl7v2_feed",       // not a type
		"test":        "stub,stub",        // twice
		"dev":         "stub,https://x",   // junk
	} {
		e := env
		if env == "test" || env == "dev" {
			e = "development"
		}
		setEnv(t, with("CORE_ENV", e, "CORE_EMR_CONNECTOR_TYPES", raw))
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "CORE_EMR_CONNECTOR_TYPES") || strings.Contains(err.Error(), raw) {
			t.Errorf("%s %q: %v", e, raw, err)
		}
	}
	setEnv(t, with("CORE_IDEMPOTENCY_HMAC_KEY_PATH", " /keys/idem.key "))
	if c, err := Load(); err != nil || c.IdempotencyHMACKeyPath != "/keys/idem.key" {
		t.Fatalf("idempotency key path: %q %v", c.IdempotencyHMACKeyPath, err)
	}
}

// The idempotency HMAC key: a file of at least 32 bytes, not a placeholder;
// errors name the variable only.
func TestLoadIdempotencyHMACKey(t *testing.T) {
	dir := t.TempDir()
	good := dir + "/good.key"
	if err := os.WriteFile(good, []byte("synthetic-idempotency-key-0123456789abcdef\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	k, err := LoadIdempotencyHMACKey(good)
	if err != nil || string(k) != "synthetic-idempotency-key-0123456789abcdef" {
		t.Fatalf("good: %q %v", k, err)
	}
	for name, content := range map[string]string{"short.key": "too-short", "ph.key": "changeme-changeme-changeme-changeme-0123"} {
		p := dir + "/" + name
		if err := os.WriteFile(p, []byte(content), 0o400); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadIdempotencyHMACKey(p); err == nil || !strings.Contains(err.Error(), "CORE_IDEMPOTENCY_HMAC_KEY_PATH") ||
			strings.Contains(err.Error(), dir) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := LoadIdempotencyHMACKey(dir + "/missing"); err == nil || strings.Contains(err.Error(), dir) {
		t.Errorf("missing: %v", err)
	}
}

// CORE_EMR_ALLOW_NULL_MRN is off unless it says true (EMR plan, Global
// Constraints); anything else stops the service, naming the variable.
func TestConfigEMRAllowNullMRN(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for raw, want := range map[string]bool{"": false, "false": false, " TRUE ": true, "true": true} {
		m := map[string]string{"CORE_EMR_ALLOW_NULL_MRN": raw}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if c, err := Load(); err != nil || c.EMRAllowNullMRN != want {
			t.Errorf("%q: %v %v", raw, c.EMRAllowNullMRN, err)
		}
	}
	for _, bad := range []string{"1", "yes", "on"} {
		m := map[string]string{"CORE_EMR_ALLOW_NULL_MRN": bad}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_EMR_ALLOW_NULL_MRN") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// CORE_OWN_MODEL_ALLOWED is off unless it says true (deploy/README.md,
// "Answering with our own model only"); anything else stops the service,
// naming the variable only.
func TestConfigOwnModelAllowed(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for raw, want := range map[string]bool{"": false, "false": false, " FALSE ": false, " TRUE ": true, "true": true} {
		m := map[string]string{"CORE_OWN_MODEL_ALLOWED": raw}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if c, err := Load(); err != nil || c.OwnModelAllowed != want {
			t.Errorf("%q: %v %v", raw, c.OwnModelAllowed, err)
		}
	}
	for _, bad := range []string{"1", "yes", "on", "gemma"} {
		m := map[string]string{"CORE_OWN_MODEL_ALLOWED": bad}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "CORE_OWN_MODEL_ALLOWED") || strings.Contains(err.Error(), "gemma") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// CORE_EMR_RETENTION_SWEEP is off unless it says true (EMR PR 9: the
// retention values wait on the privacy lead, H5); anything else stops the
// service, naming the variable.
func TestConfigEMRRetentionSweep(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for raw, want := range map[string]bool{"": false, "false": false, " TRUE ": true, "true": true} {
		m := map[string]string{"CORE_EMR_RETENTION_SWEEP": raw}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if c, err := Load(); err != nil || c.EMRRetentionSweep != want {
			t.Errorf("%q: %v %v", raw, c.EMRRetentionSweep, err)
		}
	}
	for _, bad := range []string{"1", "yes", "on"} {
		m := map[string]string{"CORE_EMR_RETENTION_SWEEP": bad}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_EMR_RETENTION_SWEEP") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// T27 (configuration half): the demo identity fixture is chosen only by
// ANALYSIS_NAMED_IDENTITY=demo-fixture, and refused with the EMR
// integration configured; any other value is refused, unechoed.
func TestNamedIdentityConfig(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	if c, err := Load(); err != nil || c.AnalysisNamedIdentity != "" {
		t.Fatalf("default: %q %v", c.AnalysisNamedIdentity, err)
	}
	base["ANALYSIS_NAMED_IDENTITY"] = "demo-fixture"
	setEnv(t, base)
	if c, err := Load(); err != nil || c.AnalysisNamedIdentity != NamedIdentityDemo {
		t.Fatalf("demo: %q %v", c.AnalysisNamedIdentity, err)
	}
	base["CORE_EMR_ENABLED"] = "true"
	setEnv(t, base)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ANALYSIS_NAMED_IDENTITY=demo-fixture is refused with CORE_EMR_ENABLED") {
		t.Fatalf("demo with EMR: %v", err)
	}
	delete(base, "CORE_EMR_ENABLED")
	base["ANALYSIS_NAMED_IDENTITY"] = "synthetic-live-xyz"
	setEnv(t, base)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ANALYSIS_NAMED_IDENTITY must be") || strings.Contains(err.Error(), "synthetic-live-xyz") {
		t.Fatalf("unknown value: %v", err)
	}
}

// Audit exports are off unless CORE_AUDIT_EXPORTS says true (analysis plan
// departure 61).
func TestConfigAuditExports(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for raw, want := range map[string]bool{"": false, "false": false, "true": true, " TRUE ": true} {
		m := map[string]string{"CORE_AUDIT_EXPORTS": raw}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if c, err := Load(); err != nil || c.AuditExports != want {
			t.Errorf("%q: %v %v", raw, c.AuditExports, err)
		}
	}
	for _, bad := range []string{"yes", "1", "on"} {
		m := map[string]string{"CORE_AUDIT_EXPORTS": bad}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_AUDIT_EXPORTS") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// 00047: the cloud reservation reaper runs by default, an hour after the
// reservation; less than 30 minutes (a reservation may still be in flight)
// or more than a week is refused, and the error never echoes the value.
func TestConfigCloudReaper(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	with := func(kv ...string) map[string]string {
		e := map[string]string{}
		for k, x := range base {
			e[k] = x
		}
		for i := 0; i+1 < len(kv); i += 2 {
			e[kv[i]] = kv[i+1]
		}
		return e
	}
	setEnv(t, base)
	c, err := Load()
	if err != nil || !c.CloudReaper || c.CloudReapAfter != time.Hour {
		t.Fatalf("default: on %v after %v (%v), want on and 1h", c.CloudReaper, c.CloudReapAfter, err)
	}
	for v, want := range map[string]bool{"on": true, "true": true, " ON ": true, "off": false, "false": false, "OFF": false} {
		setEnv(t, with("CORE_CLOUD_RESERVATION_REAPER", v))
		c, err := Load()
		if err != nil || c.CloudReaper != want {
			t.Errorf("CORE_CLOUD_RESERVATION_REAPER=%q: %v (%v), want %v", v, c.CloudReaper, err, want)
		}
	}
	for _, bad := range []string{"yes", "1", "maybe"} {
		setEnv(t, with("CORE_CLOUD_RESERVATION_REAPER", bad))
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_CLOUD_RESERVATION_REAPER must be on or off") {
			t.Errorf("CORE_CLOUD_RESERVATION_REAPER=%q: %v", bad, err)
		}
	}
	for v, want := range map[string]time.Duration{"30m": 30 * time.Minute, " 2h ": 2 * time.Hour, "168h": 168 * time.Hour, "90m": 90 * time.Minute, "": time.Hour} {
		setEnv(t, with("CORE_CLOUD_RESERVATION_REAP_AFTER", v))
		c, err := Load()
		if err != nil || c.CloudReapAfter != want {
			t.Errorf("CORE_CLOUD_RESERVATION_REAP_AFTER=%q: %v (%v), want %v", v, c.CloudReapAfter, err, want)
		}
	}
	for _, bad := range []string{"29m59s", "0s", "-1h", "17", "169h", "an hour", "5m"} {
		setEnv(t, with("CORE_CLOUD_RESERVATION_REAP_AFTER", bad))
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "CORE_CLOUD_RESERVATION_REAP_AFTER") || strings.Contains(err.Error(), bad) {
			t.Errorf("CORE_CLOUD_RESERVATION_REAP_AFTER=%q: %v", bad, err)
		}
	}
	if CloudReapAfterMin != 30*time.Minute || CloudReapAfterMax != 7*24*time.Hour || CloudReapAfterDefault != time.Hour {
		t.Error("the reaper's bounds moved; keep them with cloudreap.MinAge, MaxAge and DefaultAge and migration 00047")
	}
}

// Documents PR 4: off unless CORE_DOCUMENTS_ENABLED says true (no DOCS
// stream exists by default, documents design §13).
func TestConfigDocumentsEnabled(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	if c, err := Load(); err != nil || c.DocumentsEnabled {
		t.Fatalf("default: %v %v", c.DocumentsEnabled, err)
	}
	for raw, want := range map[string]bool{"true": true, "TRUE": true, " false ": false, "": false} {
		m := map[string]string{"CORE_DOCUMENTS_ENABLED": raw}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if c, err := Load(); err != nil || c.DocumentsEnabled != want {
			t.Errorf("%q: %v %v", raw, c.DocumentsEnabled, err)
		}
	}
	for _, bad := range []string{"yes", "1", "on"} {
		m := map[string]string{"CORE_DOCUMENTS_ENABLED": bad}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_DOCUMENTS_ENABLED") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// Notifications PR 3: off unless CORE_NOTIFY_ENABLED says true (no NOTIFY
// stream exists and core publishes nothing by default, design §15).
func TestConfigNotifyEnabled(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	setEnv(t, base)
	if c, err := Load(); err != nil || c.NotifyEnabled {
		t.Fatalf("default: %v %v", c.NotifyEnabled, err)
	}
	for raw, want := range map[string]bool{"true": true, "TRUE": true, " false ": false, "": false} {
		m := map[string]string{"CORE_NOTIFY_ENABLED": raw}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if c, err := Load(); err != nil || c.NotifyEnabled != want {
			t.Errorf("%q: %v %v", raw, c.NotifyEnabled, err)
		}
	}
	for _, bad := range []string{"yes", "1", "on"} {
		m := map[string]string{"CORE_NOTIFY_ENABLED": bad}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_NOTIFY_ENABLED") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// CORE_DELIVERY: the log sender (which sends nothing) only in development,
// and its default there; none elsewhere, so the message actions fail
// closed; anything else is refused by name, without echoing the value.
func TestDeliverySwitch(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for _, c := range []struct {
		env, flag, want string
		bad             bool
	}{
		{"", "", "", false},
		{"production", "", "", false},
		{"production", "none", "", false},
		{"development", "", DeliveryLog, false},
		{"development", "LOG", DeliveryLog, false},
		{"development", "none", "", false},
		{"production", "log", "", true},
		{"preview", "log", "", true},
		{"development", "smtp-synth-q9", "", true},
	} {
		kv := map[string]string{"CORE_ENV": c.env, "CORE_DELIVERY": c.flag}
		for k, v := range base {
			kv[k] = v
		}
		setEnv(t, kv)
		got, err := Load()
		if c.bad {
			if err == nil || !strings.Contains(err.Error(), "CORE_DELIVERY") || strings.Contains(err.Error(), "smtp-synth-q9") {
				t.Errorf("env %q flag %q: error %v", c.env, c.flag, err)
			}
			continue
		}
		if err != nil || got.Delivery != c.want {
			t.Errorf("env %q flag %q: delivery %q err %v, want %q", c.env, c.flag, got.Delivery, err, c.want)
		}
	}
}

// CORE_DELIVERY=notify (notifications PR 5) is allowed in production, and
// only with CORE_APP_URL and CORE_NOTIFY_ENABLED; ShowLinks stays off.
func TestDeliveryNotify(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey, "CORE_DELIVERY": "notify",
		"CORE_APP_URL": "https://app.example.test", "CORE_NOTIFY_ENABLED": "true"}
	setEnv(t, base)
	c, err := Load()
	if err != nil || c.Delivery != DeliveryNotify || c.ShowLinks() {
		t.Fatalf("%q %v", c.Delivery, err)
	}
	for _, drop := range []string{"CORE_APP_URL", "CORE_NOTIFY_ENABLED"} {
		m := map[string]string{}
		for k, v := range base {
			if k != drop {
				m[k] = v
			}
		}
		setEnv(t, m)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_DELIVERY=notify") {
			t.Errorf("without %s: %v", drop, err)
		}
	}
}

// CORE_APP_URL: optional; https (http only in development), a host, no
// query, fragment or credentials; refused by name, never echoed.
func TestAppURL(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for _, c := range []struct {
		env, raw, want string
		bad            bool
	}{
		{"", "", "", false},
		{"", "https://clinical.example.test/", "https://clinical.example.test", false},
		{"", "https://clinical.example.test/app", "https://clinical.example.test/app", false},
		{"development", "http://localhost:3000", "http://localhost:3000", false},
		{"", "http://clinical.example.test", "", true},
		{"", "https://clinical.example.test/?q=synth-q1", "", true},
		{"", "https://clinical.example.test/#frag", "", true},
		{"", "https://synth:pw@clinical.example.test", "", true},
		{"", "/relative", "", true},
		{"", "javascript:alert(1)", "", true},
	} {
		kv := map[string]string{"CORE_ENV": c.env, "CORE_APP_URL": c.raw}
		for k, v := range base {
			kv[k] = v
		}
		setEnv(t, kv)
		got, err := Load()
		if c.bad {
			if err == nil || !strings.Contains(err.Error(), "CORE_APP_URL") || strings.Contains(err.Error(), "synth") {
				t.Errorf("%q: error %v", c.raw, err)
			}
			continue
		}
		if err != nil || got.AppURL != c.want {
			t.Errorf("%q: %q %v, want %q", c.raw, got.AppURL, err, c.want)
		}
	}
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey, "CORE_ENV": "development"})
	if got, err := Load(); err != nil || !got.ShowLinks() {
		t.Errorf("development with the log sender shows links: %v %v", got.ShowLinks(), err)
	}
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey, "CORE_ENV": "development", "CORE_DELIVERY": "none"})
	if got, err := Load(); err != nil || got.ShowLinks() {
		t.Errorf("no sender, no link: %v %v", got.ShowLinks(), err)
	}
	setEnv(t, map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey})
	if got, err := Load(); err != nil || got.ShowLinks() {
		t.Errorf("production never shows links: %v %v", got.ShowLinks(), err)
	}
}

// CORE_RETENTION_SWEEP (the platform retention sweep) is off by default;
// report counts only; delete starts only with the privacy sign-off's
// reference and every type's signed-off period (H5). Anything else stops
// the service, naming the variable.
func TestConfigRetentionSweep(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	load := func(kv map[string]string) (Config, error) {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range kv {
			m[k] = v
		}
		setEnv(t, m)
		return Load()
	}
	all := "records=2190, documents=2190,pending_corrections=365,audit_log=2190"
	for raw, want := range map[string]string{"": "off", "off": "off", " Report ": "report"} {
		c, err := load(map[string]string{"CORE_RETENTION_SWEEP": raw})
		if err != nil || c.RetentionSweep.Mode != want {
			t.Errorf("%q: %q %v", raw, c.RetentionSweep.Mode, err)
		}
	}
	c, err := load(map[string]string{"CORE_RETENTION_SWEEP": "delete", "CORE_RETENTION_SIGNOFF": "PRV-2026-0001",
		"CORE_RETENTION_CONFIRMED": all})
	if err != nil || c.RetentionSweep.Mode != "delete" || c.RetentionSweep.Signoff != "PRV-2026-0001" ||
		c.RetentionSweep.Confirmed["records"] != 2190 || c.RetentionSweep.Confirmed["pending_corrections"] != 365 ||
		len(c.RetentionSweep.Confirmed) != 4 {
		t.Errorf("delete: %+v %v", c.RetentionSweep, err)
	}
	for name, kv := range map[string]map[string]string{
		"bad mode":            {"CORE_RETENTION_SWEEP": "on"},
		"delete, no sign-off": {"CORE_RETENTION_SWEEP": "delete", "CORE_RETENTION_CONFIRMED": all},
		"delete, a name":      {"CORE_RETENTION_SWEEP": "delete", "CORE_RETENTION_SIGNOFF": "Jane Doe", "CORE_RETENTION_CONFIRMED": all},
		"delete, no periods":  {"CORE_RETENTION_SWEEP": "delete", "CORE_RETENTION_SIGNOFF": "PRV-2026-0001"},
		"delete, a type missing": {"CORE_RETENTION_SWEEP": "delete", "CORE_RETENTION_SIGNOFF": "PRV-2026-0001",
			"CORE_RETENTION_CONFIRMED": "records=2190,documents=2190,pending_corrections=365"},
		"delete, unknown type": {"CORE_RETENTION_SWEEP": "delete", "CORE_RETENTION_SIGNOFF": "PRV-2026-0001",
			"CORE_RETENTION_CONFIRMED": all + ",letters=30"},
		"delete, twice": {"CORE_RETENTION_SWEEP": "delete", "CORE_RETENTION_SIGNOFF": "PRV-2026-0001",
			"CORE_RETENTION_CONFIRMED": all + ",records=2000"},
		"delete, zero": {"CORE_RETENTION_SWEEP": "delete", "CORE_RETENTION_SIGNOFF": "PRV-2026-0001",
			"CORE_RETENTION_CONFIRMED": "records=0,documents=2190,pending_corrections=365,audit_log=2190"},
		"report, bad periods": {"CORE_RETENTION_SWEEP": "report", "CORE_RETENTION_CONFIRMED": "records=x"},
	} {
		if _, err := load(kv); err == nil || !strings.Contains(err.Error(), "CORE_RETENTION_") {
			t.Errorf("%s: want an error naming the variable, got %v", name, err)
		}
	}
}

// Drafts are off unless CORE_DRAFTS says true (draft autosave design,
// 1 Dec 2026: on after privacy sign-off).
func TestConfigDrafts(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	for raw, want := range map[string]bool{"": false, "false": false, "true": true, " TRUE ": true} {
		m := map[string]string{"CORE_DRAFTS": raw}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if c, err := Load(); err != nil || c.Drafts != want {
			t.Errorf("%q: %v %v", raw, c.Drafts, err)
		}
	}
	for _, bad := range []string{"yes", "1", "on"} {
		m := map[string]string{"CORE_DRAFTS": bad}
		for k, v := range base {
			m[k] = v
		}
		setEnv(t, m)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "CORE_DRAFTS") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// CORE_QUESTION_TEXT_TTL (the 24-hour text purge, owner decision 10 Dec
// 2026) is on by default at 24 hours; 1h to 24h is accepted, anything
// longer or malformed stops the service; off only in development.
func TestConfigQuestionTextTTL(t *testing.T) {
	base := map[string]string{"MFA_ENCRYPTION_KEY": goodKey, "BFF_SERVICE_KEYS": goodKey}
	load := func(kv map[string]string) (Config, error) {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range kv {
			m[k] = v
		}
		setEnv(t, m)
		return Load()
	}
	c, err := load(nil)
	if err != nil || c.QuestionTextTTL != 24*time.Hour {
		t.Fatalf("default: %v %v", c.QuestionTextTTL, err)
	}
	for raw, want := range map[string]time.Duration{"24h": 24 * time.Hour, " 12h ": 12 * time.Hour, "1h": time.Hour,
		"90m": 90 * time.Minute} {
		if c, err := load(map[string]string{"CORE_QUESTION_TEXT_TTL": raw}); err != nil || c.QuestionTextTTL != want {
			t.Errorf("%q: %v %v", raw, c.QuestionTextTTL, err)
		}
	}
	for _, raw := range []string{"25h", "24h1s", "48h", "59m", "0", "0s", "-1h", "24", "forever", "off", "OFF"} {
		_, err := load(map[string]string{"CORE_QUESTION_TEXT_TTL": raw})
		if err == nil || !strings.Contains(err.Error(), "CORE_QUESTION_TEXT_TTL") {
			t.Errorf("%q accepted outside development: %v", raw, err)
		}
		if err != nil && len(raw) >= 3 && raw != "off" && raw != "OFF" && strings.Contains(err.Error(), raw) {
			t.Errorf("%q: the error echoes the value: %v", raw, err)
		}
	}
	for _, raw := range []string{"off", " Off "} {
		d, err := ParseQuestionTextTTL(raw, true)
		if err != nil || d != 0 {
			t.Errorf("%q in development: %v %v", raw, d, err)
		}
	}
	if _, err := ParseQuestionTextTTL("25h", true); err == nil {
		t.Error("development accepts longer than 24h")
	}
}
