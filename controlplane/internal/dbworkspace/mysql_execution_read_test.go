package dbworkspace

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestMySQLPinnedDescriptorPreservesReadBoundaries(t *testing.T) {
	table := mysqlQueryTable{schema: "acceptance", name: "items"}
	base := "CREATE TABLE `items` (`id` int NOT NULL AUTO_INCREMENT,`value` varchar(64) DEFAULT 'alpha',PRIMARY KEY (`id`)) ENGINE=InnoDB AUTO_INCREMENT=9 DEFAULT CHARSET=utf8mb4"
	first, err := mysqlDDLReadFacts(base, table)
	if err != nil {
		t.Fatal("ordinary pinned InnoDB descriptor rejected", err)
	}
	second, err := mysqlDDLReadFacts(strings.Replace(base, "AUTO_INCREMENT=9", "AUTO_INCREMENT=9001", 1), table)
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatal("row insertion changed the metadata proof", err)
	}
	for _, definition := range []string{
		strings.Replace(base, "InnoDB", "MyISAM", 1),
		strings.Replace(base, "TABLE `items`", "TEMPORARY TABLE `items`", 1),
		strings.Replace(base, "TABLE `items`", "TABLE `other`", 1),
		"CREATE VIEW items AS SELECT 1",
		"CREATE TABLE items LIKE other",
		"CREATE TABLE items(id int, value int AS (id+1)) ENGINE=InnoDB",
		"CREATE TABLE items(id int, value varchar(40) DEFAULT (uuid())) ENGINE=InnoDB",
		base + "; SELECT 1",
		base + " /*!50100 PARTITION BY HASH(id) PARTITIONS 2 */",
	} {
		if _, err := mysqlDDLReadFacts(definition, table); !errors.Is(err, ErrQueryCapability) {
			t.Errorf("unsupported descriptor acquired read protection: %s; %v", definition, err)
		}
	}
	secret := "CREATE TABLE items(id int,password varchar(40)) ENGINE=InnoDB"
	if _, err := mysqlDDLReadFacts(secret, table); err != nil {
		t.Fatal("credential-like column name rejected a supported table", err)
	}
}
