# ajx puts this first in PATH, as docker and docker-compose, while the commands of a trial run. What would remove or stop
# a container or volume that is not of the attempt is not run. All else goes to the real program as it came. ajx writes above these
# lines: G, this folder ("theirs": what is not of the attempt; "silent": docker did not say), AT, the stage, and OWN, the attempt's
# compose project. When the folder is gone meanwhile, nothing is removed.
me=${0##*/} real= file= IFS=:
been=${AJX_DOCKER_BEEN:-:}$G/$me: # a wrapper of the person that comes back here, or the script of another ajx, gets the docker behind it
set -f
for d in $PATH; do
  file=${d:-.}/$me
  if [ "$d" = "$G" ] || [ ! -f "$file" ] || [ ! -x "$file" ]; then continue; fi
  real=$file
  case $been in *":$file:"*) ;; *) break ;; esac
done
unset IFS
set +f
case $been in *":$real:"*":$real:"*":$real:"*":$real:"*) real= ;; esac # they only call each other
[ "$real" ] || { echo "$me: not found" >&2; exit 127; }
export AJX_DOCKER_BEEN="$been$real:"
[ ! "$AJX_DOCKER_ASKS" ] || exec "$real" "$@"

# The command is word $n; docker's own options are the words before $g.
n=0 g=0 i=0 skip= verb= group=
[ "$me" != docker-compose ] || group=compose
for a; do
  i=$((i + 1))
  if [ "$skip" ]; then skip=; continue; fi
  case $a in
  -c | --context | -H | --host | -l | --log-level | --config | --workdir | --tlscacert | --tlscert | --tlskey | \
    -f | --file | -p | --project-name | --profile | --env-file | --project-directory | --parallel | --progress | --ansi) skip=1 ;;
  -*) ;;
  compose | container | volume | system | stack) if [ "$group" ]; then verb=$a; else group=$a g=$i; fi ;;
  *) verb=$a ;;
  esac
  if [ "$verb" ]; then n=$i; break; fi
done
[ $g -gt 0 ] || g=$n
case $AT:$group.$verb in
*:compose.down | *:compose.rm | *:compose.kill | *:compose.stop) ;;
teardown:.rm | teardown:.kill | teardown:.stop | teardown:container.rm | teardown:container.remove | teardown:container.kill | \
  teardown:container.stop | teardown:container.prune | teardown:volume.rm | teardown:volume.remove | teardown:volume.prune | \
  teardown:system.prune | teardown:stack.rm | teardown:stack.remove | teardown:stack.down) ;;
*)
  case "$group.$verb $* " in compose.up*" -d "* | compose.up*" --detach "* | compose.up*" --wait "*) ;; compose.up*) : >"$G/later" ;; esac # it can stand in the background
  case $group.$verb in compose.up | compose.create | compose.run | compose.start | .run | .create | container.run | container.create | volume.create) : >"$G/brought" ;; esac
  exec "$real" "$@"
  ;;
esac
[ -s "$G/theirs" ] || [ -e "$G/silent" ] || [ ! -e "$G/theirs" ] || exec "$real" "$@"

t=$G/$$
{ mkdir "$t" && : >"$t/hit"; } 2>/dev/null || { echo "ajx did not run this $me command: the commands of the trial are over" >&2; exit 1; }
trap 'rm -rf "$t"' EXIT
trap 'exit 130' HUP INT TERM
on() { rm -rf "$t"; exec "$real" "$@"; }
# ask K WORDS ARGS: the first K-1 of ARGS, then WORDS (quoted for eval). K 0: docker itself, for docker-compose.
ask() (
  export AJX_DOCKER_ASKS=1
  k=$1 words=$2 j=0
  shift 2
  for a; do
    j=$((j + 1))
    shift
    [ $j -ge "$k" ] || set -- "$@" "$a"
  done
  if [ "$k" = 0 ]; then eval "docker $words"; else eval "\"\$real\" \"\$@\" $words"; fi
)
quoted() { printf "'%s'" "$(printf %s "$1" | sed "s/'/'\\\\''/g")"; }
[ "$me" != docker-compose ] || g=0
no() {
  echo "ajx did not run this $me command: $1" >&2
  echo "$2" >>"$G/held"
  exit 1
}
ask $g "ps -q" "$@" >"$t/out" 2>&1 </dev/null || on "$@" # docker is off: it says so itself

if [ "$group" = compose ]; then # compose itself tells what it would do, with the same words and variables
  j=0 plain= piped=
  case " $* " in *" - "* | *"-f- "* | *"=- "* | */dev/fd/* | */dev/stdin*) piped=1 ;; esac # can be read only once: the real one gets it
  case " $* " in *" --progress"*) plain=1 ;; esac # an older one has no such option
  (
    export COMPOSE_PROGRESS=plain AJX_DOCKER_ASKS=1
    file=
    for a; do
      j=$((j + 1))
      shift
      [ $j != $n ] || set -- "$@" --dry-run --ansi never ${plain:+--progress plain}
      if [ "$piped" ] && [ $j -lt $n ]; then
        case $file$a in
        -f | --file) file=$a; continue ;;
        -f- | --file- | --file=- | -f/dev/* | --file/dev/* | --file=/dev/*) file=; continue ;;
        esac
        [ ! "$file" ] || set -- "$@" "$file"
        file=
      fi
      set -- "$@" "$a"
    done
    exec "$real" "$@" </dev/null
  ) >"$t/out" 2>&1 || { # one before 2.16, or a file that cannot be read twice: then the containers of the project
    : >"$t/out"
    ids=$(ask $n "ps -a -q" "$@" 2>/dev/null </dev/null | tr '\n' ' ')
    [ ! "$ids" ] || ask $g "container inspect -f 'container {{.Name}}' $ids" "$@" 2>/dev/null </dev/null | tr -d / >"$t/hit"
  }
  sed -n 's/^.*Container \([^ ]*\) .*$/container \1/p; s/^.*Volume \([^ ]*\) .*$/volume \1/p' "$t/out" >>"$t/hit"
  sed -n 's/^.*Going to remove //p' "$t/out" | tr -d , | tr ' ' '\n' | sed 's/^/container /' >>"$t/hit"
else
  i=0 skip= volumes= all= only= ids=
  for a; do
    i=$((i + 1))
    [ $i -gt $n ] || continue
    if [ "$skip" ]; then
      case $skip$a in "f"label=*) only="$only --filter $(quoted "$a")" ;; "f"all*) all=1 ;; esac
      skip=
      continue
    fi
    case $a in
    -t | --time | --timeout | -s | --signal) skip=v ;;
    --filter) skip=f ;;
    --filter=label=*) only="$only --filter $(quoted "${a#--filter=}")" ;;
    --volumes*) volumes=1 ;;
    --all* | --filter=all*) all=1 ;;
    --*) ;;
    -*a*) all=1 ;;
    -* | *[!A-Za-z0-9_./-]*) ;;
    *)
      case $group in
      volume) echo "volume $a" >>"$t/hit" ;;
      stack) ask $g "ps -a --filter label=com.docker.stack.namespace=$a --format 'container {{.Names}}'" "$@" >>"$t/hit" 2>/dev/null </dev/null ;;
      *)
        echo "container ${a#/}" >>"$t/hit"
        ids="$ids $a"
        ;;
      esac
      ;;
    esac
  done
  [ ! "$ids" ] || ask $g "container inspect -f 'container {{.Name}}' $ids" "$@" 2>/dev/null </dev/null | tr -d / >>"$t/hit"
  if [ "$verb" = prune ]; then
    [ "$group" = volume ] || ask $g "ps -a --filter status=exited --filter status=created --filter status=dead $only --format 'container {{.Names}}'" "$@" >>"$t/hit" 2>/dev/null </dev/null
    # docker before 23 removes those with a name as well
    [ "$group$all" = volume1 ] || case $(ask $g "version --format '{{.Client.APIVersion}}'" "$@" 2>/dev/null </dev/null) in
    1.[0-9] | 1.[123][0-9] | 1.4[01] | '') ;;
    *) only="$only --filter label=com.docker.volume.anonymous" ;;
    esac
    [ "$group$volumes" = container ] || [ "$group$volumes" = system ] || ask $g "volume ls --filter dangling=true $only --format 'volume {{.Name}}'" "$@" >>"$t/hit" 2>/dev/null </dev/null
  fi
fi
[ -e "$t/hit" ] || exit 1
[ -s "$t/hit" ] || on "$@"
if [ -e "$G/silent" ]; then
  grep -qv "^[a-z]* $OWN[-_]" "$t/hit" || on "$@"
  no "docker did not answer when ajx asked what is yours. Run this again" silent
fi
found=$(sort -u "$t/hit" | grep -Fx -f "$G/theirs" | tr '\n' ',' | sed 's/,$//; s/,/, /g')
[ -e "$G/theirs" ] || exit 1
[ "$found" ] || on "$@"
no "it would remove or stop what this attempt did not make: $found. If that is meant, do it yourself" "$found"
