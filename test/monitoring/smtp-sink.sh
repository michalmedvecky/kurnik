#!/bin/sh
# A mail server that takes everything and keeps it, for tests: one session on
# stdin and stdout, as `tcpsvd -E 0 25` of busybox starts it. What the client
# sends goes to the file MAIL.
cr=$(printf '\r')
say() { printf '%s\r\n' "$1"; }
say '220 sink'
in_data=
while IFS= read -r line; do
  line=${line%"$cr"}
  printf '%s\n' "$line" >>"${MAIL:-/tmp/mail}"
  if [ -n "$in_data" ]; then
    [ "$line" = . ] && in_data= && say '250 taken'
    continue
  fi
  case $line in
    [Dd][Aa][Tt][Aa]) in_data=1; say '354 go on' ;;
    [Qq][Uu][Ii][Tt]) say '221 bye'; exit ;;
    *) say '250 ok' ;;
  esac
done
