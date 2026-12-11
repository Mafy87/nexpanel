-module(np_alerts).
-behaviour(gen_server).
-export([start_link/0, reload/0, stream_event/4, update_available/2, update_result/3, active/0, usage/1]).
-export([init/1, handle_call/3, handle_cast/2, handle_info/2]).

%% Telegram alerts: every 5 s, compares each server's heartbeat (and the monitored channels in it) with the rules.
%% An alert is sent once after its delay, never twice within the cooldown, and a "solved" line when it clears.
%% Everything found in the same check goes out as one message.
-define(TICK_MS, 5000).
-define(STALE_S, 20).
-define(CUT_DEDUP_S, 30).
-define(MAX_LINES, 25).
-define(K_TAG, <<"np:tg:tag">>).
-define(K_STATE, <<"np:tg:state">>).

start_link() -> gen_server:start_link({local, ?MODULE}, ?MODULE, [], []).

reload() -> gen_server:cast(?MODULE, reload).
stream_event(Id, Level, Msg, Node) -> gen_server:cast(?MODULE, {ev, Id, Level, Msg, Node}).
update_available(Tag, Cur) -> gen_server:cast(?MODULE, {upd_new, Tag, Cur}).
update_result(Kind, Job, Msg) -> gen_server:cast(?MODULE, {upd, Kind, Job, iolist_to_binary(Msg)}).
active() -> try gen_server:call(?MODULE, active, 5000) catch _:_ -> [] end.

init([]) ->
    erlang:send_after(5000, self(), tick),
    S = #{cfg => np_telegram:defaults(), started => np_util:now(), mon => #{}, names => #{}, prev => #{}, conds => #{}, last => #{}, cuts => #{}, queue => []},
    {ok, maps:merge(S, restore())}.

%% alerts already sent survive a panel restart (an update): they are not sent again
restore() ->
    try np_kv:q(["GET", ?K_STATE]) of
        B when is_binary(B) -> case binary_to_term(B, [safe]) of M when is_map(M) -> maps:with([conds, last, prev, cuts], M); _ -> #{} end;
        _ -> #{}
    catch _:_ -> #{}
    end.

keep(S) ->
    catch np_kv:q(["SET", ?K_STATE, term_to_binary(maps:with([conds, last, prev, cuts], S)), "EX", "3600"]),
    S.

handle_call(active, _, #{conds := C, names := N} = S) ->
    L = [#{<<"server_id">> => Sid, <<"server">> => maps:get(Sid, N, <<"NexPanel">>), <<"text">> => T, <<"since">> => Since,
           <<"state">> => case Sent of true -> <<"sent">>; muted -> <<"muted">>; false -> <<"pending">> end}
         || #{sid := Sid, text := T, since := Since, sent := Sent} <- maps:values(C)],
    {reply, lists:sort(fun(A, B) -> maps:get(<<"since">>, A) =< maps:get(<<"since">>, B) end, L), S};
handle_call(_, _, S) -> {reply, ok, S}.

handle_cast(reload, S) -> {noreply, S#{cfg := np_telegram:config()}};
handle_cast({ev, Id, Level, Msg, Node}, #{mon := Mon, cuts := Cu} = S) ->
    case is_map_key(Id, Mon) andalso cut(Level, Msg) of
        true ->
            Now = np_util:now(),
            {L, _} = maps:get({Node, Id}, Cu, {[], <<>>}),
            L2 = case L of [T | _] when Now - T < ?CUT_DEDUP_S -> L; _ -> [Now | L] end,
            {noreply, S#{cuts := Cu#{{Node, Id} => {L2, Msg}}}};
        false -> {noreply, S}
    end;
handle_cast({upd_new, Tag, Cur}, S) ->
    Cfg = np_telegram:config(),
    Old = np_kv:q(["GET", ?K_TAG]),
    case np_telegram:ready(Cfg) andalso opt(Cfg, <<"available">>) andalso Old =/= Tag of
        true ->
            np_kv:q(["SET", ?K_TAG, Tag]),
            {noreply, push(0, info, ["NexPanel ", Tag, " is available (installed: ", Cur, "). Open Updates in the panel to install it."], S#{cfg := Cfg})};
        false -> {noreply, S}
    end;
handle_cast({upd, Kind, Job, Msg}, S) ->
    Cfg = np_telegram:config(),
    V = case np_db:val("SELECT version FROM update_jobs WHERE id = $1", [Job]) of X when is_binary(X) -> X; _ -> <<"?">> end,
    case np_telegram:ready(Cfg) andalso opt(Cfg, atom_to_binary(Kind)) of
        true when Kind =:= done -> {noreply, push(0, ok, ["Update to NexPanel ", V, " finished: ", Msg], S#{cfg := Cfg})};
        true -> {noreply, push(0, problem, ["Update to NexPanel ", V, " failed: ", Msg], S#{cfg := Cfg})};
        false -> {noreply, S}
    end;
handle_cast(_, S) -> {noreply, S}.

handle_info(tick, S) ->
    erlang:send_after(?TICK_MS, self(), tick),
    {noreply, try run(S) catch C:E:St -> logger:warning("np_alerts: ~p:~p ~p", [C, E, St]), S end};
handle_info(_, S) -> {noreply, S}.

opt(Cfg, K) -> maps:get(K, maps:get(<<"updates">>, Cfg)).

push(Sid, Sev, Text, #{queue := Q} = S) -> S#{queue := [{Sid, Sev, iolist_to_binary(Text)} | Q]}.

%% a source cut: it dropped while playing, or it failed
cut(<<"error">>, _) -> true;
cut(<<"warning">>, M) -> binary:match(M, <<"dropped">>) =/= nomatch;
cut(_, _) -> false.

run(S0) ->
    Cfg = np_telegram:config(),
    S = S0#{cfg := Cfg},
    case np_telegram:ready(Cfg) of
        false -> S#{conds := #{}, cuts := #{}, prev := #{}, queue := [], mon := #{}};
        true -> keep(flush(check(S, np_util:now())))
    end.

check(#{cfg := Cfg, cuts := Cu} = S, Now) ->
    Ch = maps:get(<<"channels">>, Cfg),
    W = maps:get(<<"flap_window_min">>, Ch) * 60,
    Cuts = maps:filtermap(fun(_, {L, M}) -> case [T || T <- L, Now - T =< W] of [] -> false; L2 -> {true, {L2, M}} end end, Cu),
    Srv = np_db:rows("SELECT id, name, role, extract(epoch FROM last_seen)::bigint AS seen FROM servers WHERE enabled ORDER BY id", []),
    Ctx = S#{mon := monitored(Ch), cuts := Cuts, now => Now},
    {Obs, Off, P, Ctx2} = lists:foldl(fun(Sv, Acc) -> server(Sv, Ctx, Acc) end, {[], [], #{}, Ctx}, Srv),
    S2 = maps:without([now], Ctx2),
    eval(lists:reverse(Obs), Off, Now, S2#{prev := P, names := maps:from_list([{I, label(I, N, R)} || #{<<"id">> := I, <<"name">> := N, <<"role">> := R} <- Srv])}).

%% "LBTest (LB)": every alert says which server and what it is
label(I, N, R) ->
    Kind = case {I, R} of {1, _} -> <<"Main">>; {_, <<"main">>} -> <<"Main">>; {_, <<"proxy">>} -> <<"Proxy">>; _ -> <<"LB">> end,
    <<N/binary, " (", Kind/binary, ")">>.

monitored(Ch) ->
    Rows = case maps:get(<<"scope">>, Ch) of
               <<"selected">> -> np_db:rows("SELECT id, name FROM streams WHERE id = ANY($1::bigint[]) AND NOT stopped", [maps:get(<<"ids">>, Ch)]);
               _ -> np_db:rows(["SELECT id, name FROM streams WHERE enabled AND always_on AND NOT stopped AND NOT ", np_lines:module_sql()], [])
           end,
    maps:from_list([{I, N} || #{<<"id">> := I, <<"name">> := N} <- Rows]).

on(R, K) -> maps:get(<<"on">>, maps:get(K, R)).
rv(R, K, F) -> maps:get(F, maps:get(K, R)).

%% observations: {Key, ServerId, true, #{delay, text, sev, since}} (problem now), {Key, Sid, false, #{rtext}} (fine now),
%% {Key, Sid, keep, _} (no data this time: leave it as it is)
server(#{<<"id">> := Sid, <<"seen">> := Seen}, #{cfg := Cfg, now := Now, prev := P0, started := T0} = Ctx, {Obs, Off, P, C}) ->
    R = np_telegram:rules(Cfg, Sid),
    %% heartbeats come every 10 s: two missed ones = the server stopped reporting
    Stats = case np_cluster:node_stats(Sid) of
                #{<<"ts">> := Ts} when is_integer(Ts), Now - Ts > ?STALE_S -> {stale, Ts};
                X -> X
            end,
    case Stats of
        undefined when Seen =:= null -> {Obs, Off, P, C};
        %% the panel just (re)started: servers have not had the time to report again yet
        Y when (Y =:= undefined orelse is_tuple(Y)) andalso Now - T0 < 30 -> {Obs, [Sid | Off], maps:merge(P, maps:with([Sid], P0)), C};
        {stale, Last} -> offline(Sid, Last, R, Now, P0, {Obs, Off, P, C});
        undefined -> offline(Sid, Seen, R, Now, P0, {Obs, Off, P, C});
        St ->
            U = usage(St),
            O = [{{offline, Sid}, Sid, false, #{rtext => <<"Back online">>}} || on(R, <<"offline">>)]
                ++ level(cpu, <<"CPU">>, maps:get(<<"cpu">>, U), R, Sid, Ctx, 5, "")
                ++ level(ram, <<"RAM">>, maps:get(<<"ram">>, U), R, Sid, Ctx, 5, mem(St, <<"mem_used">>, <<"mem_total">>))
                ++ level(disk, <<"Disk">>, maps:get(<<"disk">>, U), R, Sid, Ctx, 2, disk_detail(St))
                ++ channels(Sid, St, R, Ctx),
            {C2, Ev} = engine(Sid, St, maps:get(Sid, P0, undefined), R, C),
            {lists:reverse(O) ++ Obs, Off, P#{Sid => snap(St)}, lists:foldl(fun({Sv, T}, A) -> push(Sid, Sv, T, A) end, C2, Ev)}
    end.

offline(Sid, Seen, R, Now, P0, {Obs, Off, P, C}) ->
    O = [{{offline, Sid}, Sid, true, #{delay => rv(R, <<"offline">>, <<"after_s">>), since => Seen, sev => problem,
                                       text => fun(_) -> ["Offline: no report for ", dur(Now - Seen)] end}} || on(R, <<"offline">>)],
    {O ++ Obs, [Sid | Off], maps:merge(P, maps:with([Sid], P0)), C}.

usage(St) ->
    Pct = fun(A, B) -> case {maps:get(A, St, null), maps:get(B, St, null)} of
                           {X, Y} when is_number(X), is_number(Y), Y > 0 -> round(X * 100 / Y);
                           _ -> null
                       end end,
    #{<<"cpu">> => case maps:get(<<"cpu">>, St, null) of V when is_number(V) -> round(V); _ -> null end,
      <<"ram">> => Pct(<<"mem_used">>, <<"mem_total">>),
      <<"disk">> => case fullest(St) of none -> Pct(<<"disk_used">>, <<"disk_total">>); {P, _} -> round(P) end}.

%% the fullest of the server's disks: a full system disk is never hidden by a big storage disk with room left
fullest(St) ->
    Ds = case maps:get(<<"disks">>, St, []) of L when is_list(L) -> L; _ -> [] end,
    case [{U * 100 / T, D} || #{<<"total">> := T, <<"used">> := U} = D <- Ds, is_number(T), T > 0, is_number(U)] of
        [] -> none;
        Fs -> lists:last(lists:keysort(1, Fs))
    end.

disk_detail(St) ->
    case fullest(St) of
        {_, #{<<"path">> := P, <<"used">> := U, <<"total">> := T}} -> [" (", P, ": ", gb(U), " of ", gb(T), ")"];
        _ -> mem(St, <<"disk_used">>, <<"disk_total">>)
    end.

mem(St, A, B) ->
    case {maps:get(A, St, null), maps:get(B, St, null)} of
        {X, Y} when is_number(X), is_number(Y) -> [" (", gb(X), " of ", gb(Y), ")"];
        _ -> ""
    end.

gb(B) -> io_lib:format("~.1f GB", [B / 1073741824]).

%% CPU, RAM, disk: above the limit for the chosen time (back to normal a few points under the limit)
level(K, Label, V, R, Sid, #{conds := C0}, Hyst, Extra) ->
    Kb = atom_to_binary(K),
    case on(R, Kb) of
        false -> [];
        true when V =:= null -> [{{K, Sid}, Sid, keep, #{}}];
        true ->
            Lim = rv(R, Kb, <<"pct">>),
            For = case K of disk -> 0; _ -> rv(R, Kb, <<"for_min">>) * 60 end,
            case V >= Lim orelse is_map_key({K, Sid}, C0) andalso V >= Lim - Hyst of
                true -> [{{K, Sid}, Sid, true, #{delay => For, sev => problem,
                                                 text => fun(D) -> [Label, " at ", integer_to_binary(V), "%", Extra,
                                                                    [[" for ", dur(D)] || For > 0], " (limit ", integer_to_binary(Lim), "%)"] end}}];
                false -> [{{K, Sid}, Sid, false, #{rtext => [Label, " back to ", integer_to_binary(V), "%"]}}]
            end
    end.

%% monitored channels running on this server: down for longer than the delay, or cut too often
channels(Sid, St, R, #{cfg := Cfg, mon := Mon, cuts := Cu}) ->
    Ch = maps:get(<<"channels">>, Cfg),
    Streams = case maps:get(<<"streams">>, St, #{}) of M when is_map(M) -> M; _ -> #{} end,
    Down = on(R, <<"channel_down">>),
    Flap = on(R, <<"channel_flap">>),
    Max = maps:get(<<"flap_cuts">>, Ch),
    Win = maps:get(<<"flap_window_min">>, Ch),
    lists:append([
        [{{down, Sid, Id}, Sid, true, #{delay => maps:get(<<"down_after_s">>, Ch), sev => problem,
                                        text => fun(D) -> [Name, " is down for ", dur(D), err(H)] end}}
         || Down, H <- [maps:get(integer_to_binary(Id), Streams, null)], is_map(H), maps:get(<<"status">>, H, null) =/= <<"online">>] ++
        [{{down, Sid, Id}, Sid, false, #{rtext => [Name, " is back online"]}}
         || Down, H <- [maps:get(integer_to_binary(Id), Streams, null)], is_map(H), maps:get(<<"status">>, H, null) =:= <<"online">>] ++
        [case maps:get({Sid, Id}, Cu, {[], <<>>}) of
             {L, Last} when length(L) >= Max ->
                 {{flap, Sid, Id}, Sid, true, #{sev => warn, text => fun(_) -> [Name, " cut ", integer_to_binary(length(L)), " times in the last ",
                                                                               integer_to_binary(Win), " min (last: ", short(Last), ")"] end}};
             _ -> {{flap, Sid, Id}, Sid, false, #{}}
         end || Flap]
        || {Id, Name} <- maps:to_list(Mon)]).

err(H) ->
    case maps:get(<<"error">>, H, null) of
        E when is_binary(E), E =/= <<>> -> [" (", short(E), ")"];
        _ -> ""
    end.

%% no source address ever reaches Telegram
short(B) ->
    T = lists:foldl(fun({Re, R}, A) -> re:replace(A, Re, R, [global, {return, binary}]) end, B,
                    [{"^\\[server [0-9]+\\] ", ""}, {"[a-z][a-z0-9+.-]*://[^\\s\"')]+", "[source]"},
                     {"\\b[0-9]{1,3}(\\.[0-9]{1,3}){3}(:[0-9]+)?\\b", "[address]"}]),
    case string:length(T) > 90 of true -> [string:slice(T, 0, 90), <<"…"/utf8>>]; false -> T end.

snap(St) ->
    Streams = case maps:get(<<"streams">>, St, #{}) of M when is_map(M) -> M; _ -> #{} end,
    #{up => maps:get(<<"uptime_s">>, St, null),
      st => maps:from_list([{K, U} || {K, #{<<"status">> := <<"online">>, <<"uptime">> := U}} <- maps:to_list(Streams), is_integer(U)])}.

%% the server rebooted (its uptime went back), or most of its channels started over at once (engine restarted);
%% a seamless engine switch keeps the channels' uptime, so it is not reported
engine(_, _, undefined, _, C) -> {C, []};
engine(Sid, St, #{up := U0, st := P}, R, #{last := L, cfg := Cfg} = C) ->
    Now = np_util:now(),
    Free = Now - maps:get({engine, Sid}, L, 0) >= maps:get(<<"cooldown_min">>, Cfg) * 60,
    Streams = case maps:get(<<"streams">>, St, #{}) of M when is_map(M) -> M; _ -> #{} end,
    Old = [{K, U} || {K, U} <- maps:to_list(P), U >= 60],
    Reset = [K || {K, U} <- Old, case maps:get(K, Streams, null) of
                                     #{<<"status">> := <<"online">>, <<"uptime">> := U1} when is_integer(U1) -> U1 < U;
                                     H when is_map(H) -> true;
                                     _ -> false
                                 end],
    Up = maps:get(<<"uptime_s">>, St, null),
    Ev = case on(R, <<"engine">>) andalso Free of
             false -> [];
             true when is_integer(Up), is_integer(U0), Up < U0 -> [{warn, ["Server rebooted (up for ", dur(Up), ")"]}];
             true when length(Reset) >= 3, length(Reset) * 2 >= length(Old) ->
                 [{warn, ["Streaming engine restarted: ", integer_to_binary(length(Reset)), " of ", integer_to_binary(length(Old)),
                          " channels reconnected to their source"]}];
             true -> []
         end,
    {case Ev of [] -> C; _ -> C#{last := L#{{engine, Sid} => Now}} end, Ev}.

eval(Obs, Off, Now, #{conds := C0, last := L0, cfg := Cfg} = S) ->
    Cool = maps:get(<<"cooldown_min">>, Cfg) * 60,
    Res = maps:get(<<"resolved">>, Cfg),
    {C1, L1, S1} = lists:foldl(fun(O, Acc) -> step(O, Now, Cool, Res, C0, Acc) end, {#{}, L0, S}, Obs),
    %% a server that stopped reporting keeps its other alerts as they are
    Kept = maps:filter(fun(K, #{sid := Sid}) -> lists:member(Sid, Off) andalso not is_map_key(K, C1) end, C0),
    S1#{conds := maps:merge(Kept, C1), last := L1}.

step({K, _, keep, _}, _, _, _, C0, {C, L, S}) ->
    case maps:find(K, C0) of {ok, V} -> {C#{K => V}, L, S}; error -> {C, L, S} end;
step({K, Sid, true, I}, Now, Cool, _, C0, {C, L, S}) ->
    #{since := Since, sent := Sent} = Old = maps:get(K, C0, #{since => maps:get(since, I, Now), sent => false}),
    Text = iolist_to_binary((maps:get(text, I))(Now - Since)),
    Due = Now - Since >= maps:get(delay, I, 0),
    Free = Now - maps:get(K, L, 0) >= Cool,
    {Sent2, L2, S2} = case Sent =/= true andalso Due of
                          true when Free -> {true, L#{K => Now}, push(Sid, maps:get(sev, I, problem), Text, S)};
                          true -> {muted, L, S};
                          false -> {Sent, L, S}
                      end,
    {C#{K => Old#{sid => Sid, text => Text, sent => Sent2}}, L2, S2};
step({K, Sid, false, I}, Now, _, Res, C0, {C, L, S}) ->
    case {maps:get(K, C0, undefined), maps:get(rtext, I, undefined)} of
        {#{sent := true, since := Since}, R} when Res, R =/= undefined -> {C, L, push(Sid, ok, [R, " after ", dur(Now - Since)], S)};
        _ -> {C, L, S}
    end.

flush(#{queue := []} = S) -> S;
flush(#{queue := Q, cfg := Cfg, names := N} = S) ->
    Html = compose(lists:reverse(Q), N),
    spawn(fun() -> np_telegram:deliver(Cfg, Html, <<"alert">>) end),
    S#{queue := []}.

%% one message: a block per server (problems first), long lists are cut
compose(Items, Names) ->
    Sids = lists:foldl(fun({Sid, _, _}, A) -> case lists:member(Sid, A) of true -> A; false -> A ++ [Sid] end end, [], Items),
    Svc = case np_db:setting(<<"service_name">>) of X when is_binary(X), X =/= <<>> -> X; _ -> <<"NexPanel">> end,
    Blocks = [block(maps:get(Sid, Names, case Sid of 0 -> <<"Updates">>; _ -> <<"Server ", (integer_to_binary(Sid))/binary>> end),
                    [{Sv, T} || {S, Sv, T} <- Items, S =:= Sid]) || Sid <- Sids],
    Head = iolist_to_binary([<<"🔔 <b>"/utf8>>, np_telegram:esc(Svc), <<"</b> · "/utf8>>, integer_to_binary(length(Items)), " alert",
                             [$s || length(Items) > 1], "\n"]),
    fit([iolist_to_binary(L) || L <- lists:append(Blocks)], Head).

%% whole lines only (a cut never breaks the HTML), under Telegram's 4096 characters
fit([], Acc) -> Acc;
fit([L | T], Acc) when byte_size(Acc) + byte_size(L) =< 3800 -> fit(T, <<Acc/binary, L/binary>>);
fit(T, Acc) -> <<Acc/binary, (iolist_to_binary([<<"… and "/utf8>>, integer_to_binary(length(T)), " more lines"]))/binary>>.

block(Name, L) ->
    Ord = fun(problem) -> 0; (warn) -> 1; (info) -> 2; (ok) -> 3 end,
    S = lists:sort(fun({A, _}, {B, _}) -> Ord(A) =< Ord(B) end, L),
    {Show, Rest} = lists:split(min(?MAX_LINES, length(S)), S),
    [["\n<b>", np_telegram:esc(Name), "</b>\n"] | [[icon(Sv), " ", np_telegram:esc(T), "\n"] || {Sv, T} <- Show]]
        ++ [[<<"… and "/utf8>>, integer_to_binary(length(Rest)), " more\n"] || Rest =/= []].

icon(problem) -> <<"🔴"/utf8>>;
icon(warn) -> <<"🟠"/utf8>>;
icon(info) -> <<"🔵"/utf8>>;
icon(ok) -> <<"🟢"/utf8>>.

dur(S) when S < 60 -> [integer_to_binary(max(0, S)), " s"];
dur(S) when S < 3600 -> [integer_to_binary(S div 60), " min"];
dur(S) when S < 86400 -> [integer_to_binary(S div 3600), " h ", integer_to_binary(S rem 3600 div 60), " min"];
dur(S) -> [integer_to_binary(S div 86400), " d ", integer_to_binary(S rem 86400 div 3600), " h"].
