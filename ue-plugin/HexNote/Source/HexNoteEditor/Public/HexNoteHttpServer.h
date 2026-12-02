// Copyright HexNote. All Rights Reserved.

#pragma once

#include "CoreMinimal.h"
#include "HttpRouteHandle.h"
#include "Templates/Atomic.h"

class FHexNoteLinkResolver;
class IHttpRouter;
struct FHttpServerRequest;
struct FHttpServerResponse;

/**
 * Localhost-only (127.0.0.1) authenticated HTTP bridge server hosted inside Unreal Editor
 * using UE 5.9's FHttpServerModule. All Unreal API handlers marshal onto ENamedThreads::GameThread.
 */
class HEXNOTEEDITOR_API FHexNoteHttpServer
{
public:
	explicit FHexNoteHttpServer(FHexNoteLinkResolver* InResolver);
	~FHexNoteHttpServer();

	/** Binds a free port on 127.0.0.1, generates a 64-hex bearer token, and registers all /ue/* routes. */
	bool Start();

	/** Unbinds all routes and clears the loopback bind address pin. */
	void Stop();

	bool IsRunning() const { return bRunning && BoundPort > 0; }
	int32 GetPort() const { return BoundPort; }
	const FString& GetToken() const { return BearerToken; }

private:
	static FString GenerateBearerToken();
	static bool FindHeaderValue(const FHttpServerRequest& Request, const FString& HeaderName, FString& OutValue);
	static bool IsLoopbackOrigin(const FString& Origin);
	static bool ConstantTimeEquals(const FString& A, const FString& B);
	static void ApplyCorsHeaders(FHttpServerResponse& Response, const FString& AllowedOrigin);
	static TUniquePtr<FHttpServerResponse> MakeJsonResponse(
		const FString& JsonBody,
		int32 StatusCode,
		const FString& AllowedOrigin);

	bool AuthorizeRequest(
		const FHttpServerRequest& Request,
		FString& OutAllowedOrigin,
		bool& bOutIsPreflight,
		TUniquePtr<FHttpServerResponse>& OutEarlyResponse) const;

	FHexNoteLinkResolver* Resolver = nullptr;
	TSharedPtr<TAtomic<bool>> bIsAlive;
	TSharedPtr<IHttpRouter> Router;
	TArray<FHttpRouteHandle> RouteHandles;

	int32 BoundPort = 0;
	FString BearerToken;
	bool bRunning = false;
};
