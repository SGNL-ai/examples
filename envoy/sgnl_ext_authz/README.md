# Envoy External Authorization Example
This Envoy external authorization service is a gRPC server which accepts an authorization request from the Envoy proxy, authorizes the request with the SGNL Access Service, and sends an authorization response back to the Envoy proxy.

# Prerequisites
1. You have an SGNL environment up and running.
   
2. You have an example backend API (Integrated with Envoy) you want to provide authorization for.
 
3. You have configured SGNL connectors to ingest data and have defined the appropriate relationship mappings.
 
4. You have created SGNL policy snippets and policies for evaluation.
 
5. You have a test Envoy proxy. See [installing the envoy proxy](https://www.envoyproxy.io/docs/envoy/latest/start/install) for more details.
 
6. You will need Git to clone this examples repository. You can follow the steps to install Git [here](https://github.com/git-guides/install-git).

7. You have a Go development environment, version 1.27.5 or later. You can install Go by following this [link](https://go.dev/doc/install).

8. Finally, you will need an API testing tool such as [Postman](https://www.postman.com/). 


See our [Help Guides](https://help.sgnl.ai) for steps on configuring data sources and policies.


## Security

This is example code. Read these points before you copy it.

- The authorization service trusts the `principal` request header. A client that can send this header can act as any user. The sample Envoy configuration removes the header from every inbound request. It then sets the header from the `sub` claim of a verified JWT. Keep both steps in any configuration that you build from this sample.
- The sample JWT settings use a placeholder key. Replace the issuer, the audience and the key with the values from your identity provider. Use a claim whose value is the principal ID in SGNL.
- The authorization service listens on `127.0.0.1` by default. Set `listen_address` only when Envoy runs on another host. The gRPC port has no TLS and no authentication, so restrict network access to it.
- Keep `failure_mode_allow` set to `false` in the Envoy configuration. If it is `true`, Envoy allows every request when the authorization service is down.
- Use an `https://` URL for `sgnl_url`.
- The query string is not part of the asset ID that SGNL evaluates. Write policies for the path only.
- Envoy removes the `Authorization` header and the `access_token` query parameter before it forwards a request to the backend.
- Envoy accepts a token that has no `exp` claim. Make sure that your identity provider always sets `exp`.
- The JWT check applies to routes under the `/` prefix. Requests such as `OPTIONS *` do not match it. Do not add a route that handles them without the same filters.
- Envoy waits 5 seconds for the authorization service (`timeout` in the `grpc_service` block). The service waits 4 seconds for SGNL (`sgnl_timeout` in the code). If you change one value, keep the Envoy value higher.
- Run the unit tests with `go test ./...` after you change the service.

## Steps For Running The Example


1. Clone the example repo using Git from [here](https://github.com/SGNL-ai/examples.git).


2. Switch to the /envoy/sgnl_ext_authz directory.


3. Tidy up dependencies. Run the following command.
   
   ```go mod tidy``` 

4. Compile the Envoy authorization service. Run the following command.
   
   ```go build ./sgnl_grpc_server.go```

5. Update the authorization service configuration. Change directory to the config directory. Edit the config.json file and replace the following configuration items: 
   
   ```"sgnl_token": "Bearer {token value}```

   ```"sgnl_url": "{sgnl access service url}"```

	 ```"service_port": {port}```

	 ```"log_level": {Info, Error, Or Debug}```

	 Optional: ```"listen_address": "{address}"``` sets the address that the service listens on. The default is ```127.0.0.1```.


6. Start the authorization service.
   
   ```./sgnl_grpc_server```

7. The log level is set to Info by default (you may also set it to Error or Debug). You should see two log lines that look like:

  ```json
    {"level":"info","msg":"Current log level is Info","time":"2023-05-03T15:04:00-05:00"}
    {"level":"info","msg":"Service port: :8223","time":"2023-05-03T15:04:00-05:00"}
  ```

8. Change to the ```/envoy_config``` directory and the ```sgnl_ext_authz.yaml``` Envoy configuration file.

9.  Ensure the ext-authz cluster configuration section has a valid IP address and port for the authorization service. If Envoy runs on a different host from the authorization service, also set ```listen_address``` in the service configuration. Save configuration changes if any.

10. In the ```jwt_authn``` filter, replace the placeholder issuer, audience and key with the values from your identity provider.

11. Run Envoy with the updated configuration file.

    ```envoy -c ./sgnl_ext_authz.yaml -l info```

# Test With Postman
1. Create a new request and set the HTTP verb (e.g., POST) to the verb implemented by your backend API.
2. Set the URL to your Envoy proxy endpoint and URI (e.g., https://host/api/endpoint).
3. Set an ```Authorization``` header with a JWT from your identity provider:
   ```Header Name: Authorization Value: Bearer {jwt}```
   Envoy verifies the token and sets the ```principal``` header from its ```sub``` claim. A ```principal``` header that you send yourself is removed.
4. Send the request.

# Congratulations
You have run an SGNL authorization query through the [Envoy external authorization service](https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/security/ext_authz_filter#arch-overview-ext-authz). By doing this, you are taking advantage of the power SGNL has to extend the Envoy proxy with enterprise capabilities such as just-in-time access management, centralized policy management, audit, and reporting.



