#include <stdio.h>
int main(int c,char**v){for(int i=1;i<c;i++){fputs(v[i],stdout);putchar(0);}return 0;}
