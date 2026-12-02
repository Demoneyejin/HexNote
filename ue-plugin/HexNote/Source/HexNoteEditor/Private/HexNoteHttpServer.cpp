// Copyright HexNote. All Rights Reserved.

#include "HexNoteHttpServer.h"

#include "Async/Async.h"
#include "Dom/JsonObject.h"
#include "Dom/JsonValue.h"
#include "HttpPath.h"
#include "HttpRequestHandler.h"
#include "HttpResultCallback.h"
#include "HttpServerConstants.h"
#include "HttpServerModule.h"
#include "HttpServerRequest.h"
#include "HttpServerResponse.h"
#include "IHttpRouter.h"
#include "IPAddress.h"
#include "Misc/Guid.h"
#include "Misc/Paths.h"
#include "Misc/SecureHash.h"
#include "Serialization/JsonReader.h"
#include "Serialization/JsonSerializer.h"

#include "HexNoteIntrospector.h"
#include "HexNoteLinkResolver.h"

DEFINE_LOG_CATEGORY_STATIC(LogHexNoteHttp, Log, All);

namespace
{
	FString BodyBytesToString(const TArray<uint8>& BodyBytes)
	{
		if (BodyBytes.Num() == 0)
		{
			return FString();
		}
		FUTF8ToTCHAR Converted(reinterpret_cast<const ANSICHAR*>(BodyBytes.GetData()), BodyBytes.Num());
		return FString(Converted.Length(), Converted.Get());
	}

	FString GetQueryParam(const TMap<FString, FString>& QueryParams, const FString& Key)
	{
		// UE 5.9 FHttpConnectionRequestReadContext::BuildRequest already URL-decodes QueryParams
		for (const TPair<FString, FString>& Pair : QueryParams)
		{
			if (Pair.Key.Equals(Key, ESearchCase::IgnoreCase))
			{
				return Pair.Value;
			}
		}
		return FString();
	}

	EHttpServerResponseCodes IntToHttpCode(int32 Code)
	{
		switch (Code)
		{
		case 200: return EHttpServerResponseCodes::Ok;
		case 204: return EHttpServerResponseCodes::NoContent;
		case 400: return EHttpServerResponseCodes::BadRequest;
		case 401: return EHttpServerResponseCodes::Denied;
		case 403: return EHttpServerResponseCodes::Forbidden;
		case 404: return EHttpServerResponseCodes::NotFound;
		case 405: return EHttpServerResponseCodes::BadMethod;
		case 503: return EHttpServerResponseCodes::ServiceUnavail;
		default:  return EHttpServerResponseCodes::ServerError;
		}
	}
}

FHexNoteHttpServer::FHexNoteHttpServer(FHexNoteLinkResolver* InResolver)
	: Resolver(InResolver)
	, bIsAlive(MakeShared<TAtomic<bool>>(true))
{
}

FHexNoteHttpServer::~FHexNoteHttpServer()
{
	Stop();
}

FString FHexNoteHttpServer::GenerateBearerToken()
{
	// Two 128-bit OS-generated GUIDs = 256 bits = 64 lowercase hex characters
	const FGuid G1 = FGuid::NewGuid();
	const FGuid G2 = FGuid::NewGuid();
	return G1.ToString(EGuidFormats::DigitsLower) + G2.ToString(EGuidFormats::DigitsLower);
}

bool FHexNoteHttpServer::FindHeaderValue(const FHttpServerRequest& Request, const FString& HeaderName, FString& OutValue)
{
	OutValue.Empty();
	for (const TPair<FString, TArray<FString>>& Pair : Request.Headers)
	{
		if (Pair.Key.Equals(HeaderName, ESearchCase::IgnoreCase) && Pair.Value.Num() > 0)
		{
			OutValue = Pair.Value[0];
			return true;
		}
	}
	return false;
}

bool FHexNoteHttpServer::IsLoopbackOrigin(const FString& Origin)
{
	const FString Trimmed = Origin.TrimStartAndEnd().ToLower();
	if (Trimmed.IsEmpty())
	{
		return true;
	}

	auto MatchesHostPrefix = [&Trimmed](const FString& Prefix) -> bool
	{
		if (Trimmed == Prefix)
		{
			return true;
		}
		if (Trimmed.StartsWith(Prefix + TEXT(":")))
		{
			const FString PortPart = Trimmed.Mid(Prefix.Len() + 1);
			if (PortPart.IsEmpty())
			{
				return false;
			}
			for (TCHAR C : PortPart)
			{
				if (!FChar::IsDigit(C))
				{
					return false;
				}
			}
			return true;
		}
		return false;
	};

	return MatchesHostPrefix(TEXT("http://127.0.0.1"))
		|| MatchesHostPrefix(TEXT("http://localhost"))
		|| MatchesHostPrefix(TEXT("http://[::1]"));
}

bool FHexNoteHttpServer::ConstantTimeEquals(const FString& A, const FString& B)
{
	const FTCHARToUTF8 Utf8A(*A);
	const FTCHARToUTF8 Utf8B(*B);
	if (Utf8A.Length() != Utf8B.Length())
	{
		return false;
	}
	uint8 Diff = 0;
	for (int32 i = 0; i < Utf8A.Length(); ++i)
	{
		Diff |= static_cast<uint8>(Utf8A.Get()[i]) ^ static_cast<uint8>(Utf8B.Get()[i]);
	}
	return Diff == 0;
}

void FHexNoteHttpServer::ApplyCorsHeaders(FHttpServerResponse& Response, const FString& AllowedOrigin)
{
	if (!AllowedOrigin.IsEmpty())
	{
		Response.Headers.Add(TEXT("Access-Control-Allow-Origin"), { AllowedOrigin });
		Response.Headers.Add(TEXT("Vary"), { TEXT("Origin") });
		Response.Headers.Add(TEXT("Access-Control-Allow-Headers"), { TEXT("Authorization, Content-Type") });
		Response.Headers.Add(TEXT("Access-Control-Allow-Methods"), { TEXT("GET, POST, OPTIONS") });
	}
}

TUniquePtr<FHttpServerResponse> FHexNoteHttpServer::MakeJsonResponse(
	const FString& JsonBody,
	int32 StatusCode,
	const FString& AllowedOrigin)
{
	TUniquePtr<FHttpServerResponse> Resp = FHttpServerResponse::Create(JsonBody, TEXT("application/json; charset=utf-8"));
	Resp->Code = IntToHttpCode(StatusCode);
	ApplyCorsHeaders(*Resp, AllowedOrigin);
	return Resp;
}

bool FHexNoteHttpServer::AuthorizeRequest(
	const FHttpServerRequest& Request,
	FString& OutAllowedOrigin,
	bool& bOutIsPreflight,
	TUniquePtr<FHttpServerResponse>& OutEarlyResponse) const
{
	OutAllowedOrigin.Empty();
	bOutIsPreflight = false;
	OutEarlyResponse.Reset();

	// 1. Peer address loopback enforcement (fail closed if PeerAddress is missing)
	if (!Request.PeerAddress.IsValid())
	{
		UE_LOG(LogHexNoteHttp, Warning, TEXT("Rejected request with missing PeerAddress"));
		OutEarlyResponse = MakeJsonResponse(TEXT("{\"error\":\"forbidden: missing peer address\"}"), 403, FString());
		return false;
	}
	{
		const FString PeerIp = Request.PeerAddress->ToString(/*bAppendPort=*/false);
		const bool bPeerLoopback = PeerIp == TEXT("127.0.0.1")
			|| PeerIp == TEXT("::1")
			|| PeerIp == TEXT("0:0:0:0:0:0:0:1")
			|| PeerIp == TEXT("::ffff:127.0.0.1");
		if (!bPeerLoopback)
		{
			UE_LOG(LogHexNoteHttp, Warning, TEXT("Rejected non-loopback peer %s"), *PeerIp);
			OutEarlyResponse = MakeJsonResponse(TEXT("{\"error\":\"forbidden: loopback only\"}"), 403, FString());
			return false;
		}
	}

	// 2. Origin header loopback enforcement
	FString OriginHeader;
	if (FindHeaderValue(Request, TEXT("Origin"), OriginHeader) && !OriginHeader.IsEmpty())
	{
		if (!IsLoopbackOrigin(OriginHeader))
		{
			UE_LOG(LogHexNoteHttp, Warning, TEXT("Rejected non-loopback Origin: %s"), *OriginHeader);
			OutEarlyResponse = MakeJsonResponse(TEXT("{\"error\":\"forbidden: non-loopback origin\"}"), 403, FString());
			return false;
		}
		OutAllowedOrigin = OriginHeader.TrimStartAndEnd();
	}

	// 3. Handle CORS preflight cleanly for verified loopback origins
	if (Request.Verb == EHttpServerRequestVerbs::VERB_OPTIONS)
	{
		bOutIsPreflight = true;
		TUniquePtr<FHttpServerResponse> Resp = FHttpServerResponse::Ok();
		ApplyCorsHeaders(*Resp, OutAllowedOrigin);
		OutEarlyResponse = MoveTemp(Resp);
		return true;
	}

	// 4. Bearer token verification (constant-time)
	FString AuthHeader;
	if (!FindHeaderValue(Request, TEXT("Authorization"), AuthHeader))
	{
		OutEarlyResponse = MakeJsonResponse(TEXT("{\"error\":\"unauthorized: missing Authorization header\"}"), 401, OutAllowedOrigin);
		return false;
	}

	const FString BearerPrefix = TEXT("Bearer ");
	if (!AuthHeader.StartsWith(BearerPrefix, ESearchCase::IgnoreCase))
	{
		OutEarlyResponse = MakeJsonResponse(TEXT("{\"error\":\"unauthorized: expected Bearer token\"}"), 401, OutAllowedOrigin);
		return false;
	}

	const FString ProvidedToken = AuthHeader.Mid(BearerPrefix.Len()).TrimStartAndEnd();
	if (!ConstantTimeEquals(ProvidedToken, BearerToken))
	{
		OutEarlyResponse = MakeJsonResponse(TEXT("{\"error\":\"unauthorized: invalid token\"}"), 401, OutAllowedOrigin);
		return false;
	}

	return true;
}

bool FHexNoteHttpServer::Start()
{
	check(IsInGameThread());
	if (bRunning)
	{
		return true;
	}

	BearerToken = GenerateBearerToken();
	if (bIsAlive.IsValid())
	{
		bIsAlive->Store(true);
	}
	else
	{
		bIsAlive = MakeShared<TAtomic<bool>>(true);
	}

	FHttpServerModule& HttpServerModule = FHttpServerModule::Get();
	// Ensure listeners are enabled BEFORE GetHttpRouter(..., true) so bind conflicts return nullptr immediately
	HttpServerModule.StartAllListeners();

	// Pick a deterministic-preferred free port in [47820, 47919] pinned strictly to 127.0.0.1
	const uint32 HashSeed = FCrc::StrCrc32(*FPaths::ConvertRelativePathToFull(FPaths::ProjectDir()).ToLower());
	const int32 BasePort = 47820;
	const int32 RangeSize = 100;
	const int32 StartOffset = static_cast<int32>(HashSeed % RangeSize);

	for (int32 Attempt = 0; Attempt < RangeSize; ++Attempt)
	{
		const uint32 CandidatePort = static_cast<uint32>(BasePort + ((StartOffset + Attempt) % RangeSize));
		// UE 5.9 API: pin listener strictly to loopback 127.0.0.1 regardless of Engine.ini DefaultBindAddress
		HttpServerModule.SetListenerBindAddress(CandidatePort, TEXT("127.0.0.1"));

		TSharedPtr<IHttpRouter> CandidateRouter = HttpServerModule.GetHttpRouter(CandidatePort, /*bFailOnBindFailure=*/true);
		if (CandidateRouter.IsValid())
		{
			Router = CandidateRouter;
			BoundPort = static_cast<int32>(CandidatePort);
			break;
		}
		HttpServerModule.SetListenerBindAddress(CandidatePort, TEXT(""));
	}

	if (!Router.IsValid() || BoundPort <= 0)
	{
		UE_LOG(LogHexNoteHttp, Error, TEXT("Failed to bind HexNote UE HTTP bridge on any loopback port in 47820-47919."));
		return false;
	}

	auto BindAuthJsonRoute = [this](
		const TCHAR* Path,
		EHttpServerRequestVerbs Verb,
		TFunction<void(const TMap<FString, FString>& QueryParams, const FString& BodyStr, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)> GameThreadHandler)
	{
		const EHttpServerRequestVerbs AllowedVerbs = Verb | EHttpServerRequestVerbs::VERB_OPTIONS;
		TSharedPtr<TAtomic<bool>> AliveGuard = bIsAlive;

		FHttpRouteHandle Handle = Router->BindRoute(
			FHttpPath(Path),
			AllowedVerbs,
			FHttpRequestHandler::CreateLambda(
				[this, AliveGuard, GameThreadHandler = MoveTemp(GameThreadHandler)](
					const FHttpServerRequest& Request,
					const FHttpResultCallback& OnComplete) -> bool
				{
					FString AllowedOrigin;
					bool bIsPreflight = false;
					TUniquePtr<FHttpServerResponse> EarlyResp;
					if (!AuthorizeRequest(Request, AllowedOrigin, bIsPreflight, EarlyResp))
					{
						OnComplete(MoveTemp(EarlyResp));
						return true;
					}
					if (bIsPreflight)
					{
						OnComplete(MoveTemp(EarlyResp));
						return true;
					}

					// Copy request payload before dispatching asynchronously to the GameThread
					TMap<FString, FString> QueryCopy = Request.QueryParams;
					FString BodyCopy = BodyBytesToString(Request.Body);

					AsyncTask(ENamedThreads::GameThread,
						[AliveGuard, QueryCopy = MoveTemp(QueryCopy), BodyCopy = MoveTemp(BodyCopy), AllowedOrigin, OnComplete, GameThreadHandler]()
						{
							if (!AliveGuard.IsValid() || !AliveGuard->Load())
							{
								OnComplete(MakeJsonResponse(TEXT("{\"error\":\"server shutting down\"}"), 503, AllowedOrigin));
								return;
							}
							GameThreadHandler(QueryCopy, BodyCopy, AllowedOrigin, OnComplete);
						});
					return true;
				}));

		if (Handle.IsValid())
		{
			RouteHandles.Add(Handle);
		}
	};

	// 1. GET /ue/status
	BindAuthJsonRoute(TEXT("/ue/status"), EHttpServerRequestVerbs::VERB_GET,
		[this](const TMap<FString, FString>& /*Query*/, const FString& /*Body*/, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			const FString Json = FHexNoteIntrospector::BuildStatusJson(BoundPort);
			OnComplete(MakeJsonResponse(Json, 200, AllowedOrigin));
		});

	// 2. POST /ue/navigate
	BindAuthJsonRoute(TEXT("/ue/navigate"), EHttpServerRequestVerbs::VERB_POST,
		[this](const TMap<FString, FString>& /*Query*/, const FString& Body, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			TSharedPtr<FJsonObject> Root;
			TSharedRef<TJsonReader<>> Reader = TJsonReaderFactory<>::Create(Body);
			FString Uri;
			if (!FJsonSerializer::Deserialize(Reader, Root) || !Root.IsValid() || !Root->TryGetStringField(TEXT("uri"), Uri) || Uri.IsEmpty())
			{
				OnComplete(MakeJsonResponse(FHexNoteIntrospector::MakeErrorJson(TEXT("Missing 'uri' string field in JSON body.")), 400, AllowedOrigin));
				return;
			}
			if (!Resolver)
			{
				OnComplete(MakeJsonResponse(FHexNoteIntrospector::MakeErrorJson(TEXT("Link resolver is unavailable.")), 503, AllowedOrigin));
				return;
			}
			const FString Json = FHexNoteIntrospector::BuildNavigateJson(*Resolver, Uri);
			OnComplete(MakeJsonResponse(Json, 200, AllowedOrigin));
		});

	// 3. GET /ue/search/assets?q=&class=&limit=25
	BindAuthJsonRoute(TEXT("/ue/search/assets"), EHttpServerRequestVerbs::VERB_GET,
		[](const TMap<FString, FString>& Query, const FString& /*Body*/, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			const FString Q = GetQueryParam(Query, TEXT("q"));
			const FString Cls = GetQueryParam(Query, TEXT("class"));
			const FString LimitStr = GetQueryParam(Query, TEXT("limit"));
			const int32 Limit = LimitStr.IsEmpty() ? 25 : FCString::Atoi(*LimitStr);
			const FString Json = FHexNoteIntrospector::SearchAssetsJson(Q, Cls, Limit);
			OnComplete(MakeJsonResponse(Json, 200, AllowedOrigin));
		});

	// 4. GET /ue/search/actors?q=&level=&limit=25
	BindAuthJsonRoute(TEXT("/ue/search/actors"), EHttpServerRequestVerbs::VERB_GET,
		[](const TMap<FString, FString>& Query, const FString& /*Body*/, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			const FString Q = GetQueryParam(Query, TEXT("q"));
			const FString Level = GetQueryParam(Query, TEXT("level"));
			const FString LimitStr = GetQueryParam(Query, TEXT("limit"));
			const int32 Limit = LimitStr.IsEmpty() ? 25 : FCString::Atoi(*LimitStr);
			const FString Json = FHexNoteIntrospector::SearchActorsJson(Q, Level, Limit);
			OnComplete(MakeJsonResponse(Json, 200, AllowedOrigin));
		});

	// 5. GET /ue/inspect/blueprint?path=
	BindAuthJsonRoute(TEXT("/ue/inspect/blueprint"), EHttpServerRequestVerbs::VERB_GET,
		[](const TMap<FString, FString>& Query, const FString& /*Body*/, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			const FString Path = GetQueryParam(Query, TEXT("path"));
			if (Path.IsEmpty())
			{
				OnComplete(MakeJsonResponse(FHexNoteIntrospector::MakeErrorJson(TEXT("Missing 'path' query parameter.")), 400, AllowedOrigin));
				return;
			}
			const FString Json = FHexNoteIntrospector::InspectBlueprintJson(Path);
			OnComplete(MakeJsonResponse(Json, 200, AllowedOrigin));
		});

	// 6. GET /ue/search/cpp?q=&symbol=&limit=25
	BindAuthJsonRoute(TEXT("/ue/search/cpp"), EHttpServerRequestVerbs::VERB_GET,
		[](const TMap<FString, FString>& Query, const FString& /*Body*/, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			const FString Q = GetQueryParam(Query, TEXT("q"));
			const FString Symbol = GetQueryParam(Query, TEXT("symbol"));
			const FString LimitStr = GetQueryParam(Query, TEXT("limit"));
			const int32 Limit = LimitStr.IsEmpty() ? 25 : FCString::Atoi(*LimitStr);
			const FString Json = FHexNoteIntrospector::SearchCppJson(Q, Symbol, Limit);
			OnComplete(MakeJsonResponse(Json, 200, AllowedOrigin));
		});

	// 7. POST /ue/validate-links
	BindAuthJsonRoute(TEXT("/ue/validate-links"), EHttpServerRequestVerbs::VERB_POST,
		[](const TMap<FString, FString>& /*Query*/, const FString& Body, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			TArray<FString> Uris;
			TSharedPtr<FJsonObject> Root;
			TSharedRef<TJsonReader<>> Reader = TJsonReaderFactory<>::Create(Body);
			if (FJsonSerializer::Deserialize(Reader, Root) && Root.IsValid())
			{
				const TArray<TSharedPtr<FJsonValue>>* Arr = nullptr;
				if (Root->TryGetArrayField(TEXT("uris"), Arr) && Arr)
				{
					for (const TSharedPtr<FJsonValue>& Val : *Arr)
					{
						FString Str;
						if (Val.IsValid() && Val->TryGetString(Str))
						{
							Uris.Add(Str);
						}
					}
				}
			}
			else
			{
				// Also tolerate a bare JSON array ["ue://..."]
				TArray<TSharedPtr<FJsonValue>> BareArr;
				TSharedRef<TJsonReader<>> ArrReader = TJsonReaderFactory<>::Create(Body);
				if (FJsonSerializer::Deserialize(ArrReader, BareArr))
				{
					for (const TSharedPtr<FJsonValue>& Val : BareArr)
					{
						FString Str;
						if (Val.IsValid() && Val->TryGetString(Str))
						{
							Uris.Add(Str);
						}
					}
				}
			}

			const FString Json = FHexNoteIntrospector::ValidateLinksJson(Uris);
			OnComplete(MakeJsonResponse(Json, 200, AllowedOrigin));
		});

	// 8. GET /ue/thumbnail?path= (returns raw image/png bytes)
	BindAuthJsonRoute(TEXT("/ue/thumbnail"), EHttpServerRequestVerbs::VERB_GET,
		[](const TMap<FString, FString>& Query, const FString& /*Body*/, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			const FString Path = GetQueryParam(Query, TEXT("path"));
			if (Path.IsEmpty())
			{
				OnComplete(MakeJsonResponse(FHexNoteIntrospector::MakeErrorJson(TEXT("Missing 'path' query parameter.")), 400, AllowedOrigin));
				return;
			}
			TArray<uint8> PngBytes;
			FString Error;
			if (!FHexNoteIntrospector::GetAssetThumbnailPng(Path, PngBytes, Error))
			{
				OnComplete(MakeJsonResponse(FHexNoteIntrospector::MakeErrorJson(Error), 404, AllowedOrigin));
				return;
			}
			TUniquePtr<FHttpServerResponse> Resp = FHttpServerResponse::Create(MoveTemp(PngBytes), TEXT("image/png"));
			Resp->Code = EHttpServerResponseCodes::Ok;
			ApplyCorsHeaders(*Resp, AllowedOrigin);
			OnComplete(MoveTemp(Resp));
		});

	// 9. POST /ue/capture-viewport
	BindAuthJsonRoute(TEXT("/ue/capture-viewport"), EHttpServerRequestVerbs::VERB_POST,
		[](const TMap<FString, FString>& /*Query*/, const FString& /*Body*/, const FString& AllowedOrigin, const FHttpResultCallback& OnComplete)
		{
			const FString Json = FHexNoteIntrospector::CaptureViewportJson();
			OnComplete(MakeJsonResponse(Json, 200, AllowedOrigin));
		});

	bRunning = true;
	UE_LOG(LogHexNoteHttp, Log, TEXT("HexNote UE HTTP bridge listening strictly on http://127.0.0.1:%d"), BoundPort);
	return true;
}

void FHexNoteHttpServer::Stop()
{
	if (bIsAlive.IsValid())
	{
		bIsAlive->Store(false);
	}

	if (Router.IsValid())
	{
		for (const FHttpRouteHandle& Handle : RouteHandles)
		{
			if (Handle.IsValid())
			{
				Router->UnbindRoute(Handle);
			}
		}
		RouteHandles.Empty();
		Router.Reset();
	}

	if (BoundPort > 0 && FHttpServerModule::IsAvailable() && IsInGameThread())
	{
		FHttpServerModule::Get().SetListenerBindAddress(static_cast<uint32>(BoundPort), TEXT(""));
	}

	BoundPort = 0;
	bRunning = false;
}
