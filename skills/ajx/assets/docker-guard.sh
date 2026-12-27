# ajx puts this first in PATH, as docker and docker-compose, while the commands of a trial run. What would remove or stop
# a container or volume that is not of the attempt is not run. All else goes to the real program as it came. ajx writes above these
# lines: G, this folder ("theirs": what is not of the attempt), and AT, the stage.
me=${0##*/} real= IFS=:
set -f
for d in $PATH; do
  if [ "$d" != "$G" ] && [ -f "${d:-.}/$me" ] && [ -x "${d:-.}/$me" ]; then real=${d:-.}/$me; break; fi
done
unset IFS
set +f
[ "$real" ] || { echo "$me: not found" >&2; exit 127; }

# The command is word $n; docker's own options are the words before $g.
n=0 g=0 i=0 skip= verb= group=
[ "$me" != docker-compose ] || group=compose
for a; do
  i=$((i + 1))
  if [ "$skip" ]; then skip=; continue; fi
  case $a in
  -c | --context | -H | --host | -l | --log-level | --config | --tlscacert | --tlscert | --tlskey | \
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
  case $group.$verb in compose.up | compose.create | compose.run | compose.start | .run | .create | container.run | container.create | volume.create) : >"$G/brought" ;; esac
  exec "$real" "$@"
  ;;
esac
[ -s "$G/theirs" ] || [ -e "$G/silent" ] || exec "$real" "$@"

t=$G/$$
mkdir "$t" || exit 1
trap 'rm -rf "$t"' EXIT
trap 'exit 130' HUP INT TERM
on() { rm -rf "$t"; exec "$real" "$@"; }
# ask K WORDS ARGS: the first K-1 of ARGS, then WORDS (quoted for eval). K 0: docker itself, for docker-compose.
ask() (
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
if [ -e "$G/silent" ]; then
  ask $g "ps -q" "$@" >"$t/out" 2>&1 </dev/null || on "$@"
  no "docker did not answer when ajx asked what is yours. Run this again" silent
fi

if [ "$group" = compose ]; then # compose itself tells what it would do, with the same words and variables
  j=0 plain= piped=
  case " $* " in *" - "* | *"-f- "* | *"=- "* | */dev/fd/* | */dev/stdin*) piped=1 ;; esac # can be read only once: the real one gets it
  case " $* " in *" --progress"*) plain=1 ;; esac # an older one has no such option
  (
    export COMPOSE_PROGRESS=plain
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
  ) >"$t/out" 2>&1
  code=$?
  if [ $code != 0 ] && grep -qi 'unknown flag\|no such option\|dry-run\|^usage' "$t/out"; then # before 2.16
    ids=$(ask $n "ps -a -q" "$@" 2>/dev/null </dev/null | tr '\n' ' ')
    [ ! "$ids" ] || ask $g "container inspect -f 'container {{.Name}}' $ids" "$@" >"$t/hit" 2>/dev/null </dev/null
  elif [ $code != 0 ] && [ "$piped" ]; then
    on "$@"
  elif [ $code != 0 ]; then
    cat "$t/out" >&2
    exit $code
  else
    sed -n 's/^.*Container \([^ ]*\) .*$/container \1/p; s/^.*Volume \([^ ]*\) .*$/volume \1/p' "$t/out" >"$t/hit"
    sed -n 's/^.*Going to remove //p' "$t/out" | tr -d , | tr ' ' '\n' | sed 's/^/container /' >>"$t/hit"
  fi
else
  i=0 skip= all= volumes= only= ids=
  for a; do
    i=$((i + 1))
    [ $i -gt $n ] || continue
    if [ "$skip" ]; then
      case $skip$a in "f"label=*) only="$only --filter $(quoted "$a")" ;; esac
      skip=
      continue
    fi
    case $a in
    -t | --time | --timeout | -s | --signal) skip=v ;;
    --filter) skip=f ;;
    --filter=label=*) only="$only --filter $(quoted "${a#--filter=}")" ;;
    --all) all=1 ;;
    --volumes) volumes=1 ;;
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
  [ ! "$ids" ] || ask $g "container inspect -f 'container {{.Name}}' $ids" "$@" >>"$t/hit" 2>/dev/null </dev/null
  if [ "$verb" = prune ]; then
    [ "$group" = volume ] || ask $g "ps -a --filter status=exited --filter status=created --filter status=dead $only --format 'container {{.Names}}'" "$@" >>"$t/hit" 2>/dev/null </dev/null
    [ "$group$all" = volume1 ] || only="$only --filter label=com.docker.volume.anonymous"
    [ "$group$volumes" = container ] || [ "$group$volumes" = system ] || ask $g "volume ls --filter dangling=true $only --format 'volume {{.Name}}'" "$@" >>"$t/hit" 2>/dev/null </dev/null
  fi
fi
[ -s "$t/hit" ] || on "$@"
found=$(sed 's,^container /,container ,' "$t/hit" | sort -u | grep -Fx -f "$G/theirs" | tr '\n' ',' | sed 's/,$//; s/,/, /g')
[ "$found" ] || on "$@"
no "it would remove or stop what this attempt did not make: $found. If that is meant, do it yourself" "$found"
