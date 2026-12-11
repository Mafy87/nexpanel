-module(np_clientlog).
-export([batch/2, api/5, reason/1]).

%% Logs > Client logs, like XC VM: each refused connection attempt of a line (streams on every server, apps' API, playlists,
%% TV guide, MAG, Enigma2) with what was tried (username, password, address, IP, country, app); the same attempt repeated
%% within 2 minutes adds to its count. Settings > Logs > Keep client logs (days), 0 = not logged

on() -> np_util:si(<<"keep_client_logs_days">>, 30) > 0.

%% from a server's engine: its refused stream requests, already counted together there
batch(Evs, Node) when is_list(Evs) ->
    _ = on() andalso [catch add(E#{<<"server_id">> => Node}) || E <- Evs, is_map(E)],
    ok;
batch(_, _) -> ok.

%% from a panel request (player_api, get.php, xmltv, MAG, Enigma2): written in the background, the request never waits
api(Req, Kind, Msg, User, Pass) ->
    case on() of
        false -> ok;
        true ->
            E = #{<<"kind">> => Kind, <<"msg">> => Msg, <<"user">> => bin(User), <<"pass">> => bin(Pass), <<"url">> => url(Req),
                  <<"ip">> => np_util:ip(Req), <<"ua">> => np_util:ua(Req), <<"country">> => np_util:geo_hdr(Req, <<"x-np-cc">>),
                  <<"server_id">> => np_util:int(np_util:geo_hdr(Req, <<"x-np-from">>), 1)},
            spawn(fun() -> catch add(E) end),
            ok
    end.

url(Req) ->
    Host = case cowboy_req:header(<<"x-forwarded-host">>, Req) of undefined -> cowboy_req:host(Req); H -> H end,
    Proto = cowboy_req:header(<<"x-forwarded-proto">>, Req, <<"http">>),
    Q = case cowboy_req:qs(Req) of <<>> -> <<>>; Qs -> <<"?", Qs/binary>> end,
    <<Proto/binary, "://", Host/binary, (cowboy_req:path(Req))/binary, Q/binary>>.

bin(V) when is_binary(V) -> V;
bin(_) -> <<>>.

clip(B, N) when byte_size(B) > N -> binary:part(B, 0, N);
clip(B, _) -> B.

add(E) ->
    G = fun(K, N) -> clip(bin(maps:get(K, E, <<>>)), N) end,
    {Msg, User, Pass, Ip, Url} = {G(<<"msg">>, 300), G(<<"user">>, 200), G(<<"pass">>, 200), G(<<"ip">>, 64), G(<<"url">>, 1000)},
    Srv = case maps:get(<<"server_id">>, E, 1) of S when is_integer(S) -> S; _ -> 1 end,
    Hits = case maps:get(<<"hits">>, E, 1) of H when is_integer(H), H > 0 -> H; _ -> 1 end,
    case reason(Msg) of
        skip -> ok;
        R ->
            K = <<"np:cl:", (binary:encode_hex(crypto:hash(sha, [Ip, 0, User, 0, Pass, 0, R, 0, Url, 0, integer_to_binary(Srv)]), lowercase))/binary>>,
            Upd = case np_kv:q(["GET", K]) of
                      Id0 when is_binary(Id0) -> np_db:q("UPDATE client_logs SET hits = hits + $2, last_at = now() WHERE id = $1", [np_util:int(Id0), Hits]);
                      _ -> none
                  end,
            case Upd of
                {ok, N} when N > 0 -> ok;
                _ ->
                    Line = case User of
                               <<>> -> null;
                               _ -> case np_db:val("SELECT id FROM lines WHERE username = $1 LIMIT 1", [User]) of I when is_integer(I) -> I; _ -> null end
                           end,
                    Cid = case maps:get(<<"id">>, E, null) of C when is_integer(C), C > 0 -> C; _ -> null end,
                    Id = np_db:val("INSERT INTO client_logs(reason, message, line_id, username, password, kind, content_id, url, ip, country, ua, server_id, hits) "
                                   "VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13) RETURNING id",
                                   [R, Msg, Line, User, Pass, G(<<"kind">>, 20), Cid, Url, Ip, G(<<"country">>, 8), G(<<"ua">>, 300), Srv, Hits]),
                    np_kv:q(["SET", K, integer_to_binary(Id), "EX", 120])
            end,
            ok
    end.

%% the refusal's code (Logs > Client logs > Reason), from the message the viewer got
reason(Msg) ->
    [M | _] = binary:split(Msg, <<" (">>),
    case M of
        <<"invalid credentials">> -> <<"invalid_login">>;
        <<"INVALID_CREDENTIALS">> -> <<"invalid_login">>;
        <<"line disabled">> -> <<"line_disabled">>;
        <<"BANNED">> -> <<"line_disabled">>;
        <<"line expired">> -> <<"line_expired">>;
        <<"max connections reached">> -> <<"max_connections">>;
        <<"line plays from another server">> -> <<"max_connections">>;
        <<"line already in use from another IP">> -> <<"one_ip">>;
        <<"too many movies at the same time">> -> <<"max_movies">>;
        <<"ip locked">> -> <<"ip_locked">>;
        <<"ip blocked">> -> <<"ip_blocked">>;
        <<"ip banned">> -> <<"ip_banned">>;
        <<"user agent locked">> -> <<"ua_locked">>;
        <<"empty user agent">> -> <<"empty_ua">>;
        <<"isp locked">> -> <<"isp_locked">>;
        <<"country locked">> -> <<"country">>;
        <<"country not allowed">> -> <<"country">>;
        <<"VPN and proxy connections are not allowed">> -> <<"vpn">>;
        <<"connections from servers are not allowed">> -> <<"hosting">>;
        <<"restreaming not allowed">> -> <<"restream">>;
        <<"output format disabled">> -> <<"format">>;
        <<"output format not allowed">> -> <<"format">>;
        <<"preview link expired">> -> <<"preview">>;
        <<"connection closed by admin">> -> <<"closed">>;
        <<"E2_DEVICE_LOCK_FAILED">> -> <<"device_locked">>;
        <<"restrictions on playlists and API">> -> <<"restricted">>;
        <<"content not available">> -> <<"content">>;
        <<"content disabled">> -> <<"content">>;
        <<"timeshift is not enabled for this channel">> -> <<"content">>;
        <<"line expiring soon">> -> skip;
        <<>> -> skip;
        _ -> <<"other">>
    end.
