# ajx puts this first in PATH, as docker and docker-compose, while the commands of a trial run. What would remove or stop
# a container, volume or network that is not of the attempt is not run. All else goes to the real program as it came. ajx writes above these
# lines: ajx_dir, this folder, ajx_also, a second one with the same (a command can delete the first with the reports), ("theirs": what is not of the attempt; "silent": docker did not say), ajx_at, the stage, ajx_own, the
# attempt's compose project, ajx_server, which docker the lists are of, with ajx_usual, what leads there, ajx_began, when the attempt began, and ajx_since, when the first command began (empty: a silent docker's things go only by ajx_own). When the folder is gone meanwhile, nothing is removed. Every name here begins with ajx_: a shell hands a
# variable of the person on with the value that the script gives it.
ajx_was=$AJX_DOCKER_BEEN
ajx_me=${0##*/} ajx_real= ajx_file= IFS=:
ajx_been=${AJX_DOCKER_BEEN:-:}$ajx_dir/$ajx_me: # a wrapper of the person that comes back here, or the script of another ajx, gets the docker behind it
set -f
for ajx_d in $PATH; do
  ajx_file=${ajx_d:-.}/$ajx_me
  if [ "$ajx_d" = "$ajx_dir" ] || { [ "$ajx_also" ] && [ "$ajx_d" = "$ajx_also" ]; } || [ ! -f "$ajx_file" ] || [ ! -x "$ajx_file" ]; then continue; fi
  ajx_real=$ajx_file
  case $ajx_been in *":$ajx_file:"*) ;; *) break ;; esac
done
unset IFS
set +f
case $ajx_been in *":$ajx_real:"*":$ajx_real:"*":$ajx_real:"*":$ajx_real:"*) ajx_real= ;; esac # they only call each other
[ "$ajx_real" ] || { echo "$ajx_me: not found" >&2; exit 127; }
export AJX_DOCKER_BEEN="$ajx_been$ajx_real:"
[ ! "$AJX_DOCKER_ASKS" ] || exec "$ajx_real" "$@"
other() { [ -r "$ajx_dir/theirs" ] || [ ! -r "$ajx_also/theirs" ] || [ ! -x "$ajx_also/$ajx_me" ] || AJX_DOCKER_BEEN=$ajx_was exec "$ajx_also/$ajx_me" "$@"; } # the list is gone here
other "$@"
note() { echo "$1" 2>/dev/null >>"$ajx_dir/held" || echo "$1" 2>/dev/null >>"$ajx_also/held"; }

# The command is word $ajx_n; docker's own options are the words before $ajx_g.
ajx_n=0 ajx_g=0 ajx_i=0 ajx_skip= ajx_verb= ajx_group= ajx_to= ajx_way=
ajx_host=$DOCKER_HOST ajx_rest=" $DOCKER_CONTEXT ${DOCKER_CONFIG:-$HOME/.docker}"
if [ "$ajx_host$ajx_rest" != "$ajx_usual" ]; then
  ajx_user=${ajx_host#*://}; ajx_user=${ajx_user%%[/?#]*} # ajx_usual has no password
  case $ajx_host in *://*) case $ajx_user in *:*@*) ajx_host=${ajx_host%%://*}://${ajx_user%%:*}@${ajx_user##*@}${ajx_host#*://"$ajx_user"} ;; esac ;; esac
  [ "$ajx_host$ajx_rest" = "$ajx_usual" ] || ajx_way=1 # the command itself says which docker
fi
[ "$ajx_me" != docker-compose ] || ajx_group=compose
for ajx_a; do
  ajx_i=$((ajx_i + 1))
  [ "$ajx_skip" != h ] || ajx_to=$ajx_a
  if [ "$ajx_skip" ]; then ajx_skip=; continue; fi
  case $ajx_a in -H* | --host* | -c* | --context* | --config*) ajx_way=1 ;; esac
  case $ajx_a in
  -H | --host) ajx_skip=h ;;
  --host=*) ajx_to=${ajx_a#*=} ;;
  -c | --context | -l | --log-level | --config | --workdir | --tlscacert | --tlscert | --tlskey | \
    -f | --file | -p | --project-name | --profile | --env-file | --project-directory | --parallel | --progress | --ansi) ajx_skip=1 ;;
  -*) ;;
  compose | container | volume | network | system | stack) if [ "$ajx_group" ]; then ajx_verb=$ajx_a; else ajx_group=$ajx_a ajx_g=$ajx_i; fi ;;
  *) ajx_verb=$ajx_a ;;
  esac
  if [ "$ajx_verb" ]; then ajx_n=$ajx_i; break; fi
done
[ $ajx_g -gt 0 ] || ajx_g=$ajx_n
case "$ajx_group.$ajx_verb $* " in ".context "*" use "*) # the trial does it itself: a setup leads the attempt there, for a check or a cleanup it is a visit
  "$ajx_real" "$@" || exit
  case $ajx_at$ajx_way in
  prepare) AJX_DOCKER_ASKS=1 "$ajx_real" info --format '{{.ID}}' 2>/dev/null </dev/null | tr -dc A-Za-z0-9 ;;
  esac 2>/dev/null >"$ajx_dir/switched"
  echo 2>/dev/null >"$ajx_dir/named"
  exit 0
  ;;
esac
[ ! "$ajx_way" ] || echo 2>/dev/null >"$ajx_dir/named"
[ ! -e "$ajx_dir/switched" ] || ajx_way=1
ajx_first=$ajx_server
[ ! "$ajx_way" ] || ajx_server=
case $ajx_at:$ajx_group.$ajx_verb in
*. | *:.context | *:.help | *:.login | *:.logout | *:.version | *:compose.version | *:compose.config) ajx_server= ;; # these reach no container
teardown:* | *.down | *.rm | *.remove | *.kill | *.stop | *.prune) ;;
*) ajx_server= ;;
esac
if [ "$ajx_server" = slow ]; then
  echo "ajx did not run this $ajx_me command: docker does not say which server it is. Run this again" >&2
  note silent
  exit 1
elif [ "$ajx_server" ]; then # `docker context use` can lead to another docker at any time: docker says which one it is
  [ "$ajx_me" = docker ] || ajx_file=docker # else $ajx_file is the real one
  ajx_now=$(AJX_DOCKER_ASKS=1 "$ajx_file" info --format '{{.ID}}' 2>/dev/null </dev/null | tr -dc A-Za-z0-9)
  if [ "$ajx_now" != "$ajx_server" ] && { [ "$ajx_now" ] || AJX_DOCKER_ASKS=1 "$ajx_file" ps -q >/dev/null 2>&1 </dev/null; }; then
    echo "ajx did not run this $ajx_me command: docker leads to another server than before, so it can reach what is yours there" >&2
    note elsewhere
    exit 1
  fi
fi
case $ajx_at:$ajx_group.$ajx_verb in
*:compose.down | *:compose.rm | *:compose.kill | *:compose.stop) ;;
teardown:.rm | teardown:.kill | teardown:.stop | teardown:container.rm | teardown:container.remove | teardown:container.kill | \
  teardown:container.stop | teardown:container.prune | teardown:volume.rm | teardown:volume.remove | teardown:volume.prune | \
  teardown:network.rm | teardown:network.remove | teardown:network.prune | teardown:system.prune | teardown:stack.rm | teardown:stack.remove | teardown:stack.down) ;;
*)
  case "$ajx_group.$ajx_verb $* " in compose.up*" -d "* | compose.up*" --detach "* | compose.up*" --wait "*) ;; compose.up*) : >"$ajx_dir/later" ;; esac # it can stand in the background
  case $ajx_group.$ajx_verb in compose.up | compose.create | compose.run | compose.start | .run | .create | container.run | container.create | volume.create | network.create) : >"$ajx_dir/brought" ;; esac
  exec "$ajx_real" "$@"
  ;;
esac
[ "$ajx_way" ] || [ -s "$ajx_dir/theirs" ] || [ -e "$ajx_dir/silent" ] || [ ! -r "$ajx_dir/theirs" ] || exec "$ajx_real" "$@"

ajx_t=$ajx_dir/$$
{ mkdir "$ajx_t" && : >"$ajx_t/hit"; } 2>/dev/null || { other "$@"; note lost; echo "ajx did not run this $ajx_me command: the commands of the trial are over, or the list of what is yours is gone" >&2; exit 1; }
trap 'rm -rf "$ajx_t"' EXIT
trap 'exit 130' HUP INT TERM
on() {
  if [ -e "$ajx_t/hit" ] && [ -r "$ajx_dir/theirs" ] && { echo 1 >"$ajx_t/room"; } 2>/dev/null && [ -s "$ajx_t/room" ]; then rm -rf "$ajx_t"; exec "$ajx_real" "$@"; fi
  other "$@" # the folder went while this looked. On a full disk nothing that was found is on record
  no "its list of what is yours is gone, or the disk is full, so it cannot tell what that would remove" lost
}
# ask K WORDS ARGS: the first K-1 of ARGS, then WORDS (quoted for eval). K 0: docker itself, for docker-compose.
ask() (
  export AJX_DOCKER_ASKS=1
  ajx_k=$1 ajx_words=$2 ajx_j=0
  shift 2
  for ajx_a; do
    ajx_j=$((ajx_j + 1))
    shift
    [ $ajx_j -ge "$ajx_k" ] || set -- "$@" "$ajx_a"
  done
  if [ "$ajx_k" = 0 ]; then eval "docker \${ajx_to:+-H \"\$ajx_to\"} $ajx_words"; else eval "\"\$ajx_real\" \"\$@\" $ajx_words"; fi
)
quoted() { printf "'%s'" "$(printf %s "$1" | sed "s/'/'\\\\''/g")"; }
[ "$ajx_me" != docker-compose ] || ajx_g=0
no() {
  echo "ajx did not run this $ajx_me command: $1" >&2
  note "$2"
  exit 1
}
ask $ajx_g "ps -q" "$@" >"$ajx_t/out" 2>&1 </dev/null || on "$@" # docker is off: it says so itself
ajx_aged= # the lists are of another server than the one that this command names: the age tells
[ ! "$ajx_way" ] || [ ! "$ajx_first" ] || [ "$(ask $ajx_g "info --format '{{.ID}}'" "$@" 2>/dev/null </dev/null | tr -dc A-Za-z0-9)" = "$ajx_first" ] || ajx_aged=1 ajx_since=$ajx_began

if [ "$ajx_group" = compose ]; then # compose itself tells what it would do, with the same words and variables
  ajx_j=0 ajx_plain= ajx_piped=
  case " $* " in *" - "* | *"-f- "* | *"=- "* | */dev/fd/* | */dev/stdin*) ajx_piped=1 ;; esac # can be read only once: the real one gets it
  case " $* " in *" --progress"*) ajx_plain=1 ;; esac # an older one has no such option
  (
    export COMPOSE_PROGRESS=plain AJX_DOCKER_ASKS=1
    ajx_file=
    for ajx_a; do
      ajx_j=$((ajx_j + 1))
      shift
      [ $ajx_j != $ajx_n ] || set -- "$@" --dry-run --ansi never ${ajx_plain:+--progress plain}
      if [ "$ajx_piped" ] && [ $ajx_j -lt $ajx_n ]; then
        case $ajx_file$ajx_a in
        -f | --file) ajx_file=$ajx_a; continue ;;
        -f- | --file- | --file=- | -f/dev/* | --file/dev/* | --file=/dev/*) ajx_file=; continue ;;
        esac
        [ ! "$ajx_file" ] || set -- "$@" "$ajx_file"
        ajx_file=
      fi
      set -- "$@" "$ajx_a"
    done
    exec "$ajx_real" "$@" </dev/null
  ) >"$ajx_t/out" 2>&1 || { # one before 2.16, or a file that cannot be read twice: then the containers of the project
    : >"$ajx_t/out"
    ajx_ids=$(ask $ajx_n "ps -a -q" "$@" 2>/dev/null </dev/null | tr '\n' ' ')
    [ ! "$ajx_ids" ] || ask $ajx_g "container inspect -f 'container {{.Name}}' $ajx_ids" "$@" 2>/dev/null </dev/null | tr -d / >"$ajx_t/hit"
  }
  sed -n 's/^.*Container \([^ ]*\) .*$/container \1/p; s/^.*Volume \([^ ]*\) .*$/volume \1/p; s/^.*Network \([^ ]*\) .*$/network \1/p' "$ajx_t/out" >>"$ajx_t/hit"
  sed -n 's/^.*Going to remove //p' "$ajx_t/out" | tr -d , | tr ' ' '\n' | sed 's/^/container /' >>"$ajx_t/hit"
else
  ajx_i=0 ajx_skip= ajx_volumes= ajx_all= ajx_only= ajx_ids=
  for ajx_a; do
    ajx_i=$((ajx_i + 1))
    [ $ajx_i -gt $ajx_n ] || continue
    if [ "$ajx_skip" ]; then
      case $ajx_skip$ajx_a in "f"label=*) ajx_only="$ajx_only --filter $(quoted "$ajx_a")" ;; "f"all*) ajx_all=1 ;; esac
      ajx_skip=
      continue
    fi
    case $ajx_a in
    -t | --time | --timeout | -s | --signal) ajx_skip=v ;;
    --filter) ajx_skip=f ;;
    --filter=label=*) ajx_only="$ajx_only --filter $(quoted "${ajx_a#--filter=}")" ;;
    --volumes*) ajx_volumes=1 ;;
    --all* | --filter=all*) ajx_all=1 ;;
    --*) ;;
    -*a*) ajx_all=1 ;;
    -* | *[!A-Za-z0-9_./-]*) ;;
    *)
      case $ajx_group in
      volume) echo "volume $ajx_a" >>"$ajx_t/hit" ;;
      network)
        echo "network $ajx_a" >>"$ajx_t/hit"
        ask $ajx_g "network inspect -f 'network {{.Name}}' $ajx_a" "$@" >>"$ajx_t/hit" 2>/dev/null </dev/null # it can be an id
        ;;
      stack) ask $ajx_g "ps -a --filter label=com.docker.stack.namespace=$ajx_a --format 'container {{.Names}}'" "$@" >>"$ajx_t/hit" 2>/dev/null </dev/null ;;
      *)
        echo "container ${ajx_a#/}" >>"$ajx_t/hit"
        ajx_ids="$ajx_ids $ajx_a"
        ;;
      esac
      ;;
    esac
  done
  [ ! "$ajx_ids" ] || ask $ajx_g "container inspect -f 'container {{.Name}}' $ajx_ids" "$@" 2>/dev/null </dev/null | tr -d / >>"$ajx_t/hit"
  if [ "$ajx_verb" = prune ]; then
    [ "$ajx_group" = volume ] || [ "$ajx_group" = network ] || ask $ajx_g "ps -a --filter status=exited --filter status=created --filter status=dead $ajx_only --format 'container {{.Names}}'" "$@" >>"$ajx_t/hit" 2>/dev/null </dev/null
    [ "$ajx_group" = volume ] || [ "$ajx_group" = container ] || ask $ajx_g "network ls --filter dangling=true $ajx_only --format 'network {{.Name}}'" "$@" >>"$ajx_t/hit" 2>/dev/null </dev/null
    # docker before 23 removes those with a name as well
    [ "$ajx_group$ajx_all" = volume1 ] || case $(ask $ajx_g "version --format '{{.Client.APIVersion}}'" "$@" 2>/dev/null </dev/null) in
    1.[0-9] | 1.[123][0-9] | 1.4[01] | '') ;;
    *) ajx_only="$ajx_only --filter label=com.docker.volume.anonymous" ;;
    esac
    [ "$ajx_group" = network ] || [ "$ajx_group$ajx_volumes" = container ] || [ "$ajx_group$ajx_volumes" = system ] || ask $ajx_g "volume ls --filter dangling=true $ajx_only --format 'volume {{.Name}}'" "$@" >>"$ajx_t/hit" 2>/dev/null </dev/null
  fi
fi
[ -s "$ajx_t/hit" ] || on "$@"
if [ "$ajx_aged" ] || [ -e "$ajx_dir/silent" ]; then
  if [ "$ajx_since" ]; then # it can be another docker, or one that is on now: the age of each thing tells
    ajx_found=$(for ajx_a in container volume network; do
      ajx_d=.Created # no case in here: the shell of macOS cannot read one inside $( )
      [ $ajx_a != volume ] || ajx_d=.CreatedAt
      [ $ajx_a != network ] || ajx_d='json .Created'
      ajx_ids=$(sed -n "s/^$ajx_a //p" "$ajx_t/hit" | sort -u | while read -r ajx_k; do printf '%s ' "$(quoted "$ajx_k")"; done)
      [ ! "$ajx_ids" ] || ask $ajx_g "$ajx_a inspect -f '$ajx_a {{.Name}} {{$ajx_d}}' $ajx_ids" "$@" 2>/dev/null </dev/null
    done | awk -v since="$ajx_since" 'function n(t, p, o) { # seconds, in UTC
        split(t, p, /[^0-9]+/)
        if (match(t, /[+-][0-9][0-9]:?[0-9][0-9]$/)) { o = substr(t, RSTART); sub(/:/, "", o); o = (o ~ /^-/ ? -1 : 1) * (substr(o, 2, 2) * 60 + substr(o, 4, 2)) }
        if (p[2] < 3) { p[1]--; p[2] += 12 }
        return (((365 * p[1] + int(p[1] / 4) - int(p[1] / 100) + int(p[1] / 400) + int((153 * p[2] - 457) / 5) + p[3]) * 24 + p[4]) * 60 + p[5] - o) * 60 + p[6]
      } { gsub(/"/, "", $3) } n($3) < n(since) { sub("/", "", $2); print $1, $2 }' | tr '\n' ',' | sed 's/,$//; s/,/, /g')
    [ "$ajx_found" ] || on "$@"
    no "it would remove or stop what was there before: $ajx_found. If that is meant, do it yourself" "$ajx_found"
  fi
  grep -qv "^[a-z]* $ajx_own[-_]" "$ajx_t/hit" || on "$@"
  no "docker did not answer when ajx asked what is yours. Run this again" silent
fi
ajx_found=$(sort -u "$ajx_t/hit" | grep -Fx -f "$ajx_dir/theirs" | tr '\n' ',' | sed 's/,$//; s/,/, /g')
[ "$ajx_found" ] || on "$@"
no "it would remove or stop what this attempt did not make: $ajx_found. If that is meant, do it yourself" "$ajx_found"
