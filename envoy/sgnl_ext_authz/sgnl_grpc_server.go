package main

/*
  Sample SGNL Envoy gRPC external authorization service.
*/
import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/net/context"
	"google.golang.org/grpc"

	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	rpcstatus "google.golang.org/genproto/googleapis/rpc/status"

	core "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	"github.com/spf13/viper"

	auth "github.com/envoyproxy/go-control-plane/envoy/service/auth/v3"
	envoy_type "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/gogo/googleapis/google/rpc"

	log "github.com/sirupsen/logrus"
)

// Structs for SGNL request and response

type sgnlRequest struct {
	Principal Principal `json:"principal"`
	Queries   []Queries `json:"queries"`
}

type sgnlResponse struct {
	Decisions          []Decisions `json:"decisions"`
	EvaluationDuration float32     `json:"evaluationDuration"`
	IssuedAt           string      `json:"issuedAt"`
	PrincipalID        string      `json:"principalId"`
}

type Principal struct {
	Id string `json:"Id"`
}

type Queries struct {
	AssetID string `json:"assetID"`
	Action  string `json:"action"`
}

type Decisions struct {
	Action   string `json:"action"`
	AssetID  string `json:"assetId"`
	Decision string `json:"decision"`
}

var (
	sgnl_url             = ""
	service_bearer_token = ""
	log_level            = ""
	sgnl_port_str        = ""
	listen_address       = "127.0.0.1"
	sgnl_timeout         = 4 * time.Second // keep below the ext_authz timeout in the Envoy config
)

type healthServer struct {
	healthpb.UnimplementedHealthServer
}

func (s *healthServer) Check(ctx context.Context, in *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	log.Debug("SGNL ext_authz health Ok.")
	// Envoy is checking health of service, all good, return that we are ok.
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func (s *healthServer) Watch(in *healthpb.HealthCheckRequest, srv healthpb.Health_WatchServer) error {
	return status.Error(codes.Unimplemented, "The watch function is not implemented.")

	//This function is needed in order to implement the health server functions. Only Check() is implemented in this example.
}

type sgnlServer struct{}

func (a *sgnlServer) Check(ctx context.Context, req *auth.CheckRequest) (*auth.CheckResponse, error) {
	log.Println("SGNL Authorization called gRPC Check()")

	// Nil-safe getters: an empty CheckRequest must not crash the service.
	httpReq := req.GetAttributes().GetRequest().GetHttp()
	if httpReq == nil {
		return denied("Malformed authorization request."), nil
	}

	b, err := json.MarshalIndent(httpReq.GetHeaders(), "", "  ")
	if err == nil {
		log.Debug("Inbound Headers: ")
		log.Debug((string(b)))
	}

	ct, err := json.MarshalIndent(req.GetAttributes().GetContextExtensions(), "", "  ")
	if err == nil {
		log.Debug("Context:")
		log.Debug((string(ct)))
	}

	// Get principal from request.
	// NOTE: this header must be set by Envoy from a verified credential
	// (jwt_authn claim_to_headers / mTLS) and stripped from client input.

	principalHeader := httpReq.GetHeaders()["principal"]

	// Get URI from request. The asset is the path only; drop the query string.

	path, _, _ := strings.Cut(httpReq.GetPath(), "?")

	// Get HTTP method from request.

	method := httpReq.GetMethod()

	if len(principalHeader) > 0 {

		// Build the request body from struct fields; never concatenate JSON.

		sgnlReq1 := &sgnlRequest{
			Principal: Principal{Id: principalHeader},
			Queries:   []Queries{{AssetID: path, Action: method}}}

		sgnlReq2, err := json.Marshal(sgnlReq1)
		if err != nil {
			log.Error("SGNL ERROR: Could not encode request to the SGNL access service: ", err)
			return denied("SGNL Authorization Result: Denied"), nil
		}

		// Initialize http client

		client := &http.Client{Timeout: sgnl_timeout}

		// Initialize request

		sgnlHTTPReq, err := http.NewRequestWithContext(ctx, "POST", sgnl_url, bytes.NewBuffer(sgnlReq2))

		if err != nil {
			log.Error("SGNL ERROR: Could not initialize request to the SGNL access service.")
			return denied("SGNL Authorization Result: Denied"), nil
		}

		// Add headers to request

		sgnlHTTPReq.Header.Add("Authorization", service_bearer_token)
		sgnlHTTPReq.Header.Add("Content-Type", "application/json")

		// Make the request to the SGNL Access Service API
		resp, err := client.Do(sgnlHTTPReq)

		if err != nil {
			log.Error("SGNL ERROR: Error while making the request to SGNL access service, ", err)
			return denied("SGNL Authorization Result: Denied"), nil
		}

		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil || resp.StatusCode != http.StatusOK {
			log.Error("SGNL ERROR: unexpected response from the access service, status ", resp.StatusCode)
			return denied("SGNL Authorization Result: Denied"), nil
		}

		var jsonResponse sgnlResponse

		// Unmarshal response into the jsonResponse struct.

		if err := json.Unmarshal(body, &jsonResponse); err != nil {
			log.Error("SGNL Error: could not unmarshal json response from the access service: ", err)
			return denied("SGNL Authorization Result: Denied"), nil
		}

		// Exactly one decision, for the asset and action that were asked about.
		if len(jsonResponse.Decisions) != 1 ||
			jsonResponse.Decisions[0].AssetID != path || jsonResponse.Decisions[0].Action != method {
			log.Error("SGNL ERROR: access service response does not match the query.")
			return denied("SGNL Authorization Result: Denied"), nil
		}

		// Check SGNL decision. If allowed, return ok. If not allowed, then return PERMISSION_DENIED and 403 Forbidden.

		if jsonResponse.Decisions[0].Decision == "Allow" {
			log.Debug("Returning rpc.OK")
			return &auth.CheckResponse{
				Status: &rpcstatus.Status{
					Code: int32(rpc.OK),
				},
				HttpResponse: &auth.CheckResponse_OkResponse{
					OkResponse: &auth.OkHttpResponse{
						Headers: []*core.HeaderValueOption{
							{
								Header: &core.HeaderValue{
									Key:   "x-custom-sgnl-authz",
									Value: "allow",
								},
							},
						},
					},
				},
			}, nil
		} else {
			log.Debug("Returning rpc.PERMISSION_DENIED and HTTP Forbidden.")
			return &auth.CheckResponse{
				Status: &rpcstatus.Status{
					Code: int32(rpc.PERMISSION_DENIED),
				},
				HttpResponse: &auth.CheckResponse_DeniedResponse{
					DeniedResponse: &auth.DeniedHttpResponse{
						Status: &envoy_type.HttpStatus{
							Code: envoy_type.StatusCode_Forbidden,
						},
						Body: "SGNL Authorization Result: Denied",
					},
				},
			}, nil

		}

	}

	// If not principal in header, then return unauthenticated.
	log.Debug("Principal not in header.")
	return &auth.CheckResponse{
		Status: &rpcstatus.Status{
			Code: int32(rpc.UNAUTHENTICATED),
		},
		HttpResponse: &auth.CheckResponse_DeniedResponse{
			DeniedResponse: &auth.DeniedHttpResponse{
				Status: &envoy_type.HttpStatus{
					Code: envoy_type.StatusCode_Unauthorized,
				},
				Body: "Principal header is malformed or was not provided. ",
			},
		},
	}, nil
}

// denied returns a PERMISSION_DENIED / 403 response; used on every error path (fail closed).
func denied(body string) *auth.CheckResponse {
	return &auth.CheckResponse{
		Status: &rpcstatus.Status{Code: int32(rpc.PERMISSION_DENIED)},
		HttpResponse: &auth.CheckResponse_DeniedResponse{
			DeniedResponse: &auth.DeniedHttpResponse{
				Status: &envoy_type.HttpStatus{Code: envoy_type.StatusCode_Forbidden},
				Body:   body,
			},
		},
	}
}

// recoverInterceptor turns a handler panic into a gRPC error instead of killing the process.
func recoverInterceptor(ctx context.Context, req interface{}, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("SGNL ERROR: recovered from panic in handler: ", r)
			resp, err = nil, status.Error(codes.Internal, "internal error")
		}
	}()
	return handler(ctx, req)
}

// listenAddr joins a host and a port. It accepts an IPv6 host with or without brackets.
func listenAddr(host, port string) string {
	return net.JoinHostPort(strings.Trim(host, "[]"), port)
}

func main() {

	// Set log format to JSON.
	log.SetFormatter(&log.JSONFormatter{})

	// Load service configuration
	viper.AddConfigPath(".")
	viper.AddConfigPath("./config")
	viper.SetConfigName("config") // Register config file name (no extension)
	viper.SetConfigType("json")   // Look for specific type

	// Read config file.

	err := viper.ReadInConfig()

	if err != nil {
		log.Error("Error reading config file.")
		os.Exit(1)
	} else {

		// Check config items.

		if len(viper.GetString("service.base_config.sgnl_url")) == 0 {
			log.Error("Missing sgnl_url configuration. Check config file.")
			os.Exit(1)
		} else {
			sgnl_url = viper.GetString("service.base_config.sgnl_url")
		}

		if len(viper.GetString("service.tokens.sgnl_token")) == 0 {
			log.Error("Missing sgnl_token configuration. Check config file.")
			os.Exit(1)
		} else {
			service_bearer_token = viper.GetString("service.tokens.sgnl_token")
		}

		if len(viper.GetString("service.base_config.service_port")) == 0 {
			log.Error("Missing service_port configuration. Check config file.")
			os.Exit(1)
		} else {
			sgnl_port_str = ":" + viper.GetString("service.base_config.service_port")
		}

		// Optional. The default is loopback, so only a local Envoy can reach the service.
		// Set a different address only when Envoy runs on another host, and protect the port.

		if v := viper.GetString("service.base_config.listen_address"); len(v) > 0 {
			listen_address = v
		}

		if len(viper.GetString("service.base_config.log_level")) == 0 {
			log.Error("Missing log_level configuration. Check config file.")
			os.Exit(1)
		} else {
			log_level = viper.GetString("service.base_config.log_level")
		}

		// Set and print log level.

		if log_level == "Debug" {
			log.SetLevel(log.DebugLevel)
			log.Debug("Current log level is " + log_level)
			log.Debug("Service port: ", sgnl_port_str)
		} else if log_level == "Error" {
			log.SetLevel(log.ErrorLevel)
			log.Error("Current log level is " + log_level)
		} else if log_level == "Info" {
			log.SetLevel(log.InfoLevel)
			log.Info("Current log level is " + log_level)
			log.Info("Service port: ", sgnl_port_str)
		}

		// Create the listener.
		grpcport := flag.String("grpcport", listenAddr(listen_address, viper.GetString("service.base_config.service_port")), "grpcport")
		listener, err := net.Listen("tcp", *grpcport)

		if err != nil {
			log.Fatalf("Failed to initialize a gRPC listener.: %v", err)
			log.Error("Faild on port: ", sgnl_port_str)
		}

		// Limit concurrent streams to 10.

		options := []grpc.ServerOption{grpc.MaxConcurrentStreams(10), grpc.UnaryInterceptor(recoverInterceptor)}

		//Create gRPC server.

		server := grpc.NewServer(options...)

		// Register the SGNL authorization service.

		auth.RegisterAuthorizationServer(server, &sgnlServer{})

		// Register the health service.

		healthpb.RegisterHealthServer(server, &healthServer{})

		// Listen and serve.

		server.Serve(listener)
	}
}
